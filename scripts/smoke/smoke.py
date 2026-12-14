#!/usr/bin/env python3
"""End-to-end smoke test of the commercial gateway against a local mock upstream.

Usage:
    go build -o "$WORK/ai-routers" ./cmd/axonhub          # any build of this repository
    python3 scripts/smoke/smoke.py --binary "$WORK/ai-routers" --workdir "$WORK/run"

Options:
    --port 18090        gateway port, on 127.0.0.1
    --mock-port 18091   port of the mock upstream (scripts/smoke/mock_upstream.py)
    --keep              keep the work dir (SQLite database, config.yml, logs) after a passing run

The work dir must not exist or be empty. The script writes config.yml there (SQLite in the work dir,
commercial.enabled, sandbox payment on, settlement_grace 5s, reconcile_interval 10s, everything else default),
generates a random init token and commercial secret key per run and hands them to the gateway through
AXONHUB_SERVER_INIT_TOKEN and AXONHUB_COMMERCIAL_SECRET_KEY, starts the mock upstream and the gateway, and walks
through the acceptance steps:
    1  config            6  unpriced model, in-flight limit, estimated charges, a wallet in debt
    2  init and sign-in  7  password change, session revocation, MFA, email without SMTP
    3  owner setup       8  plans: buy from the wallet, plan quota first, renewal, switch blocked
    4  sign-up, top-up   9  refunds through the sandbox gateway and offline
    5  metered calls     10 restart: data kept, migrations not rerun, background jobs running
Each request is printed with its status and the start of its answer. The exit code is 0 only when every check
passed. Only 127.0.0.1 is contacted; every process the script starts is stopped before it exits.
Accounts use example.com addresses and throwaway passwords that exist only in the run's database.
"""

import argparse
import base64
import hashlib
import hmac
import http.client
import json
import os
import secrets
import signal
import sqlite3
import struct
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.request
from datetime import datetime
from pathlib import Path

HERE = Path(__file__).resolve().parent
OWNER_EMAIL = "owner@example.com"
OWNER_PASSWORD = "Smoke-owner-pass-1"
TENANT_PASSWORD = "Smoke-tenant-pass-1"
NEW_PASSWORD = "Smoke-tenant-pass-2"

# Channel prices, entered in the system currency per 1M tokens. In CNY at 7.2 per USD they are $1 and $4, so with the
# default 1.2 sell multiplier the retail price is $1.2 / $4.8 per 1M and the mock's 1000 + 500 tokens cost 3600 micro-USD.
PROMPT_PRICE = "7.2"
COMPLETION_PRICE = "28.8"
MOCK_PROMPT, MOCK_COMPLETION, MOCK_BIG_COMPLETION = 1000, 500, 2_000_000
CALL_RETAIL_MICRO = 3600

NO_PROXY = urllib.request.build_opener(urllib.request.ProxyHandler({}))


class Failed(Exception):
    """A prerequisite failed; later steps cannot run."""


class Resp:
    def __init__(self, status, headers, body):
        self.status, self.headers, self.body = status, headers, body

    @property
    def json(self):
        try:
            return json.loads(self.body)
        except ValueError:
            return None

    def err_code(self):
        j = self.json
        if not isinstance(j, dict):
            return None
        e = j.get("error")
        if isinstance(e, dict):
            return e.get("code")
        return j.get("code")


def short(raw, n=260):
    text = raw.decode("utf-8", "replace") if isinstance(raw, bytes) else str(raw)
    text = " ".join(text.split())
    return text if len(text) <= n else text[:n] + "..."


def totp(secret_b32, step):
    """RFC 6238 TOTP: HMAC-SHA1, 6 digits, 30-second steps."""
    key = base64.b32decode(secret_b32 + "=" * (-len(secret_b32) % 8))
    mac = hmac.new(key, struct.pack(">Q", step), hashlib.sha1).digest()
    off = mac[-1] & 0x0F
    return "%06d" % ((struct.unpack(">I", mac[off:off + 4])[0] & 0x7FFFFFFF) % 1_000_000)


def walk_keys(obj, path=""):
    if isinstance(obj, dict):
        for k, v in obj.items():
            yield path + "." + k
            yield from walk_keys(v, path + "." + k)
    elif isinstance(obj, list):
        for i, v in enumerate(obj):
            yield from walk_keys(v, f"{path}[{i}]")


class Smoke:
    def __init__(self, args):
        self.args = args
        self.binary = str(Path(args.binary).resolve())
        self.work = Path(args.workdir).resolve()
        self.base = f"http://127.0.0.1:{args.port}"
        self.mock_base = f"http://127.0.0.1:{args.mock_port}"
        self.init_token = secrets.token_urlsafe(24)
        self.secret_key = secrets.token_hex(32)
        self.server = self.mock = None
        self.server_log = None
        self.checks, self.failures = 0, []
        self.totp_used = {}

    # ---------- output ----------

    def log(self, line):
        print(line, flush=True)
        with open(self.work / "smoke.log", "a", encoding="utf-8") as f:
            f.write(line + "\n")

    def step(self, title):
        self.log("")
        self.log("=" * 8 + " " + title)

    def expect(self, cond, what):
        self.checks += 1
        self.log(("  ok   " if cond else "  FAIL ") + what)
        if not cond:
            self.failures.append(what)
        return cond

    def need(self, cond, what):
        if not self.expect(cond, what):
            raise Failed(what)

    # ---------- HTTP ----------

    def call(self, method, path, body=None, token=None, headers=None, timeout=60, quiet=False, base=None):
        hdrs = {"Accept": "application/json"}
        data = None
        if body is not None:
            data = body if isinstance(body, bytes) else json.dumps(body).encode()
            hdrs["Content-Type"] = "application/json"
        if token:
            hdrs["Authorization"] = "Bearer " + token
        hdrs.update(headers or {})
        req = urllib.request.Request((base or self.base) + path, data=data, method=method, headers=hdrs)
        try:
            with NO_PROXY.open(req, timeout=timeout) as r:
                status, rh = r.status, r.headers
                try:
                    raw = r.read()
                except http.client.IncompleteRead as e:
                    raw = e.partial
        except urllib.error.HTTPError as e:
            status, rh, raw = e.code, e.headers, e.read()
        if not quiet:
            self.log(f"  {method} {path} -> {status} {short(raw)}")
        return Resp(status, rh, raw)

    def gql(self, token, query, variables=None, project=None):
        r = self.call("POST", "/admin/graphql", {"query": query, "variables": variables or {}}, token=token,
                      headers={"X-Project-ID": project} if project else None)
        j = r.json or {}
        return j.get("data") or {}, j.get("errors")

    def chat(self, key, text, model="smoke-chat", stream=False, max_tokens=None, timeout=60, quiet=False):
        body = {"model": model, "messages": [{"role": "user", "content": text}], "stream": stream}
        if max_tokens:
            body["max_tokens"] = max_tokens
        return self.call("POST", "/v1/chat/completions", body, token=key, timeout=timeout, quiet=quiet)

    def signin(self, email, password, **extra):
        return self.call("POST", "/admin/auth/signin", {"email": email, "password": password, **extra})

    def next_totp(self, secret):
        """A code the server has not seen: at least one step after the last one used, at most one step ahead."""
        while True:
            now = int(time.time() // 30)
            step = max(now, self.totp_used.get(secret, -1) + 1)
            if step <= now + 1:
                self.totp_used[secret] = step
                return totp(secret, step)
            time.sleep(1)

    # ---------- processes ----------

    def write_config(self):
        db = self.work / "axonhub.db"
        (self.work / "config.yml").write_text(f"""server:
  host: 127.0.0.1
  port: {self.args.port}
db:
  dialect: sqlite3
  dsn: "file:{db}?cache=shared&_fk=1&_pragma=journal_mode(WAL)"
log:
  level: info
  encoding: json
commercial:
  enabled: true
  enable_sandbox_payment: true
  settlement_grace: 5s
  reconcile_interval: 10s
""")

    def start_mock(self):
        self.mock_log = open(self.work / "mock.log", "ab")
        self.mock = subprocess.Popen([sys.executable, "-I", str(HERE / "mock_upstream.py"), "--port", str(self.args.mock_port)],
                                     stdout=self.mock_log, stderr=subprocess.STDOUT, start_new_session=True)
        self.wait_up(self.mock, self.mock_base + "/v1/models", "mock upstream")

    def start_server(self, tag):
        env = {k: v for k, v in os.environ.items() if not k.startswith("AXONHUB_")}
        env.update(AXONHUB_SERVER_INIT_TOKEN=self.init_token, AXONHUB_COMMERCIAL_SECRET_KEY=self.secret_key)
        self.server_log_path = self.work / f"server-{tag}.log"
        self.server_log = open(self.server_log_path, "ab")
        self.server = subprocess.Popen([self.binary], cwd=self.work, env=env, stdout=self.server_log,
                                       stderr=subprocess.STDOUT, start_new_session=True)
        self.wait_up(self.server, self.base + "/health", "gateway")

    def wait_up(self, proc, url, name):
        deadline = time.time() + 90
        while time.time() < deadline:
            if proc.poll() is not None:
                raise Failed(f"{name} exited with code {proc.returncode}")
            try:
                with NO_PROXY.open(url, timeout=2) as r:
                    if r.status == 200:
                        return
            except OSError:
                pass
            time.sleep(0.3)
        raise Failed(f"{name} did not come up at {url}")

    @staticmethod
    def stop(proc, wait=30):
        if proc is None or proc.poll() is not None:
            return
        proc.send_signal(signal.SIGTERM)
        try:
            proc.wait(wait)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(10)

    def db(self):
        return sqlite3.connect(f"file:{self.work / 'axonhub.db'}?mode=ro", uri=True, timeout=10)

    def server_log_lines(self, path=None):
        out = []
        for line in (path or self.server_log_path).read_text(encoding="utf-8", errors="replace").splitlines():
            try:
                out.append(json.loads(line))
            except ValueError:
                pass
        return out

    # ---------- shared lookups ----------

    def wallet(self, token):
        return self.call("GET", "/admin/commercial/wallet", token=token).json

    def ledger(self, token, quiet=True):
        return self.call("GET", "/admin/commercial/ledger?limit=200", token=token, quiet=quiet).json["items"]

    def wait_ledger(self, token, pred, what, timeout=20):
        deadline = time.time() + timeout
        while True:
            items = self.ledger(token)
            hits = [e for e in items if pred(e)]
            if hits or time.time() > deadline:
                self.expect(bool(hits), what)
                return hits
            time.sleep(0.5)

    def expect_no_inflight(self, token):
        w = self.wallet(token)["wallet"]
        self.expect(w["inflight_micro"] == 0, "no reservation left in flight")

    def settings(self):
        r = self.call("GET", "/admin/commercial/manage/settings", token=self.owner, quiet=True)
        s = r.json
        s.pop("locked_by_server", None)
        return s

    def put_settings(self, **changes):
        s = self.settings()
        for k, v in changes.items():
            if isinstance(v, dict):
                s[k].update(v)
            else:
                s[k] = v
        r = self.call("PUT", "/admin/commercial/manage/settings", s, token=self.owner, quiet=True)
        self.log(f"  PUT /admin/commercial/manage/settings {json.dumps(changes)} -> {r.status}")
        return r

    def register(self, email, first):
        r = self.call("POST", "/commercial/auth/register",
                      {"email": email, "password": TENANT_PASSWORD, "firstName": first, "lastName": "Smoke"})
        self.need(r.status == 201, f"sign-up {email} -> 201")
        j = r.json
        self.expect(j["wallet"]["balance_micro"] == 0, "sign-up credit is 0")
        user = dict(j["user"], id=j["wallet"]["user_id"])  # the user's id is a GUID object; the wallet has the number
        return user, j["token"]

    def api_key(self, token, name):
        data, errs = self.gql(token, "query { myProjects { id name } }")
        self.need(not errs and data.get("myProjects"), "tenant sees its personal project")
        project = data["myProjects"][0]["id"]
        data, errs = self.gql(token, "mutation($input: CreateAPIKeyInput!) { createAPIKey(input: $input) { id key } }",
                              {"input": {"name": name, "projectID": project}}, project=project)
        self.need(not errs and data.get("createAPIKey", {}).get("key"), "tenant creates an API key")
        return project, data["createAPIKey"]["key"]

    def topup(self, token, usd):
        r = self.call("POST", "/admin/commercial/orders", {"order_type": "topup", "amount_usd": usd, "provider": "sandbox"},
                      token=token)
        self.need(r.status == 201 and r.json["status"] == "pending", f"sandbox top-up order for ${usd} created")
        order_no = r.json["order_no"]
        r = self.call("POST", f"/admin/commercial/orders/{order_no}/sandbox-pay", token=token)
        self.need(r.status == 200 and r.json["order"]["status"] == "paid", "sandbox-pay settles the order")
        return order_no

    # ---------- steps ----------

    def step1_config(self):
        self.step("1 config")
        self.write_config()
        self.log(f"  config.yml in {self.work}; init token and secret key are random and passed through the environment")
        self.start_mock()
        self.start_server("1")
        self.expect(True, "gateway is up on " + self.base)

    def step2_init_and_signin(self):
        self.step("2 initialization and sign-in")
        r = self.call("GET", "/admin/system/status")
        self.expect(r.json == {"isInitialized": False}, "system starts uninitialized")
        body = {"ownerEmail": OWNER_EMAIL, "ownerPassword": OWNER_PASSWORD, "ownerFirstName": "Smoke",
                "ownerLastName": "Owner", "brandName": "AI Routers Smoke", "preferLanguage": "en"}
        r = self.call("POST", "/admin/system/initialize", body)
        self.expect(r.status == 403, "initialize without an init token -> 403")
        r = self.call("POST", "/admin/system/initialize", body, headers={"X-Init-Token": "wrong-" + self.init_token})
        self.expect(r.status == 403, "initialize with a wrong init token -> 403")
        r = self.call("POST", "/admin/system/initialize", body, headers={"X-Init-Token": self.init_token})
        self.need(r.status == 200 and r.json.get("success"), "initialize with the init token -> 200")
        r = self.call("POST", "/admin/system/initialize", body, headers={"X-Init-Token": self.init_token})
        self.expect(r.status == 400, "a second initialize -> 400 already initialized")

        r = self.signin(OWNER_EMAIL, OWNER_PASSWORD)
        self.need(r.status == 200 and r.json.get("token"), "owner signs in")
        self.owner = r.json["token"]
        for i in range(5):
            r = self.signin(OWNER_EMAIL, "wrong-password-%d" % i)
            self.expect(r.status == 401, f"wrong password #{i + 1} -> 401")
        r = self.signin(OWNER_EMAIL, "wrong-password-6")
        self.expect(r.status == 429 and int(r.headers.get("Retry-After", "0")) > 0,
                    f"sixth attempt is locked out -> 429, Retry-After {r.headers.get('Retry-After')}")
        r = self.signin(OWNER_EMAIL, OWNER_PASSWORD)
        self.expect(r.status == 429, "the right password is locked out too -> 429")
        r = self.call("GET", "/admin/commercial/manage/settings", token=self.owner, quiet=True)
        self.need(r.status == 200, "the owner's earlier session still works")

    def step3_owner_setup(self):
        self.step("3 owner setup: channel, models, prices, currency, commercial settings")
        data, errs = self.gql(self.owner, """mutation($input: CreateChannelInput!) {
            createChannel(input: $input) { id name status } }""", {"input": {
            "type": "openai", "name": "smoke-mock", "baseURL": self.mock_base + "/v1",
            "credentials": {"apiKey": "sk-smoke-placeholder"},
            "supportedModels": ["smoke-chat", "smoke-unpriced"], "defaultTestModel": "smoke-chat"}})
        self.need(not errs and data.get("createChannel"), "channel pointing at the mock created")
        self.channel_gid = data["createChannel"]["id"]
        channel_id = int(self.channel_gid.rsplit("/", 1)[1])
        data, errs = self.gql(self.owner, "mutation($id: ID!) { updateChannelStatus(id: $id, status: enabled) { status } }",
                              {"id": self.channel_gid})
        self.need(not errs and data["updateChannelStatus"]["status"] == "enabled", "channel enabled")
        for model_id, name in (("smoke-chat", "Smoke Chat"), ("smoke-unpriced", "Smoke Unpriced")):
            data, errs = self.gql(self.owner, """mutation($input: CreateModelInput!) {
                createModel(input: $input) { id modelID status } }""", {"input": {
                "developer": "smoke", "modelID": model_id, "type": "chat", "name": name, "icon": "OpenAI",
                "group": "smoke", "modelCard": {},
                "settings": {"associations": [{"type": "channel_model", "priority": 0,
                                               "channelModel": {"channelId": channel_id, "modelId": model_id}}]}}})
            self.need(not errs and data.get("createModel"), f"model {model_id} created")
            data, errs = self.gql(self.owner, "mutation($id: ID!) { updateModelStatus(id: $id, status: enabled) }",
                                  {"id": data["createModel"]["id"]})
            self.need(not errs and data.get("updateModelStatus"), f"model {model_id} enabled")
        data, errs = self.gql(self.owner, """mutation($cid: ID!, $input: [SaveChannelModelPriceInput!]!) {
            saveChannelModelPrices(channelId: $cid, input: $input) { id } }""", {"cid": self.channel_gid, "input": [{
            "modelId": "smoke-chat", "price": {"items": [
                {"itemCode": "prompt_tokens", "pricing": {"mode": "usage_per_unit", "usagePerUnit": PROMPT_PRICE}},
                {"itemCode": "completion_tokens", "pricing": {"mode": "usage_per_unit", "usagePerUnit": COMPLETION_PRICE}},
            ]}}]})
        self.need(not errs and data.get("saveChannelModelPrices"), f"smoke-chat priced {PROMPT_PRICE}/{COMPLETION_PRICE} per 1M")

        data, errs = self.gql(self.owner, 'mutation { updateSystemGeneralSettings(input: {currencyCode: "USD"}) }')
        self.need(not errs, "system currency set to USD")
        self.expect_public_price(8.64, 34.56, "USD")
        data, errs = self.gql(self.owner, 'mutation { updateSystemGeneralSettings(input: {currencyCode: "CNY"}) }')
        self.need(not errs, "system currency switched to CNY")
        self.expect_public_price(1.2, 4.8, "CNY (converted at cny_per_usd 7.2)")
        self.need(self.put_settings(cny_per_usd=8).status == 200, "cny_per_usd set to 8")
        self.expect_public_price(1.08, 4.32, "CNY at cny_per_usd 8")
        self.need(self.put_settings(cny_per_usd=7.2).status == 200, "cny_per_usd back to 7.2")
        self.expect_public_price(1.2, 4.8, "CNY at cny_per_usd 7.2 again")

        r = self.put_settings(allow_self_registration=True, registration_mode="open", welcome_credit_micro_usd=0,
                              payment={"sandbox_enabled": True})
        self.need(r.status == 200, "commercial settings saved: registration open, welcome credit 0, sandbox on")
        s = r.json
        self.expect(s["registration_mode"] == "open" and s["welcome_credit_micro_usd"] == 0
                    and s["payment"]["sandbox_enabled"] is True and s["cny_per_usd"] == 7.2
                    and s["sell_price_multiplier"] == 1.2, "saved settings read back")
        r = self.call("GET", "/commercial/public/auth-config")
        self.expect(r.json.get("registration_mode") == "open", "public auth-config says registration is open")

    def expect_public_price(self, want_in, want_out, label):
        deadline = time.time() + 40  # the system currency and route prices are cached for 30 seconds
        while True:
            r = self.call("GET", "/commercial/public/pricing", quiet=True)
            m = {x["model_id"]: x for x in r.json.get("models", [])}
            chat = m.get("smoke-chat", {})
            if (chat.get("input_per_1m_usd"), chat.get("output_per_1m_usd")) == (want_in, want_out) or time.time() > deadline:
                break
            time.sleep(1)
        self.log(f"  GET /commercial/public/pricing -> {r.status} smoke-chat={short(json.dumps(chat), 400)}")
        self.expect(chat.get("input_per_1m_usd") == want_in and chat.get("output_per_1m_usd") == want_out
                    and chat.get("priced") is True and chat.get("price_source") == "channel",
                    f"public price of smoke-chat in {label}: ${want_in} / ${want_out} per 1M")
        unpriced = m.get("smoke-unpriced", {})
        self.expect(unpriced.get("priced") is False, "smoke-unpriced is listed as not priced")
        self.expect("sell_price_multiplier" not in r.json and not any("cost" in k for k in walk_keys(r.json)),
                    "public price list shows neither the multiplier nor upstream cost")
        self.public_price = chat

    def step4_signup_topup(self):
        self.step("4 tenant sign-up and sandbox top-up")
        self.tenant, self.tenant_token = self.register("tenant-a@example.com", "TenantA")
        r = self.signin("tenant-a@example.com", TENANT_PASSWORD)
        self.need(r.status == 200, "tenant signs in")
        self.tenant_token = r.json["token"]
        self.project, self.key = self.api_key(self.tenant_token, "smoke-key")
        r = self.chat(self.key, "hello")
        self.expect(r.status == 402 and r.err_code() == "insufficient_balance", "gateway call at zero balance -> 402")
        r = self.call("GET", "/admin/commercial/payment-channels", token=self.tenant_token)
        self.expect(any(c.get("provider") == "sandbox" for c in r.json.get("items", [])), "sandbox channel offered")
        r = self.call("POST", "/commercial/payments/webhook/sandbox", {"order_no": "nope", "paid": True})
        self.expect(r.status == 403, "public webhook refuses sandbox -> 403")
        self.topup_order = self.topup(self.tenant_token, 10)
        w = self.wallet(self.tenant_token)["wallet"]
        self.expect(w["balance_micro"] == 10_000_000 and w["total_recharged_micro"] == 10_000_000, "wallet holds $10")
        led = self.ledger(self.tenant_token, quiet=False)
        top = [e for e in led if e["entry_type"] == "topup"]
        self.expect(len(top) == 1 and top[0]["delta_micro"] == 10_000_000 and top[0]["balance_after_micro"] == 10_000_000,
                    "one topup entry of +10,000,000 micro")
        r = self.call("POST", f"/admin/commercial/orders/{self.topup_order}/sandbox-pay", token=self.tenant_token)
        self.expect(r.status == 200 and r.json.get("already_paid") is True, "paying twice is a no-op")
        self.expect(self.wallet(self.tenant_token)["wallet"]["balance_micro"] == 10_000_000, "no double credit")

    def step5_metered_calls(self):
        self.step("5 metered calls")
        before = self.wallet(self.tenant_token)["wallet"]["balance_micro"]
        r = self.chat(self.key, "plain call")
        self.need(r.status == 200 and r.json["usage"]["prompt_tokens"] == MOCK_PROMPT, "non-stream call -> 200 with usage")
        r = self.chat(self.key, "stream call", stream=True)
        text = r.body.decode()
        self.need(r.status == 200 and "[DONE]" in text and '"completion_tokens":500' in text.replace(" ", ""),
                  "stream call -> 200, SSE ends with usage and [DONE]")
        usage = self.wait_ledger(self.tenant_token, lambda e: e["entry_type"] == "usage", "usage entries recorded")
        deadline = time.time() + 10
        while len(usage) < 2 and time.time() < deadline:
            time.sleep(0.5)
            usage = [e for e in self.ledger(self.tenant_token) if e["entry_type"] == "usage"]
        self.log("  usage entries: " + short(json.dumps(usage), 600))
        expected = round(MOCK_PROMPT * self.public_price["input_per_1m_usd"] + MOCK_COMPLETION * self.public_price["output_per_1m_usd"])
        self.expect(expected == CALL_RETAIL_MICRO, f"public price list implies {expected} micro for 1000+500 tokens")
        self.expect(len(usage) == 2 and all(e["retail_charge_micro"] == CALL_RETAIL_MICRO and e["delta_micro"] == -CALL_RETAIL_MICRO
                                           for e in usage), f"each call charged {CALL_RETAIL_MICRO} micro to the wallet")
        after = self.wallet(self.tenant_token)["wallet"]["balance_micro"]
        self.expect(before - after == 2 * CALL_RETAIL_MICRO, f"wallet went down by {before - after} micro")
        with self.db() as c:
            rows = c.execute("SELECT retail_charge_micro, upstream_cost_micro, wallet_deducted_micro, prompt_tokens, "
                             "completion_tokens FROM commercial_usage_settlements WHERE user_id = ?", (self.tenant["id"],)).fetchall()
        self.log(f"  settlements (retail, upstream, wallet, prompt, completion): {rows}")
        self.expect(sorted(rows) == [(3600, 3000, 3600, 1000, 500)] * 2, "settlement rows: retail 3600 = upstream 3000 x 1.2")

        self.expect_no_inflight(self.tenant_token)
        r = self.call("GET", "/admin/commercial/charges", token=self.tenant_token)
        self.expect(r.status == 200 and r.json["total"] == 2 and all(i["paid_from"] == "wallet" for i in r.json["items"]),
                    "charges list shows two wallet-paid calls")
        leaks = []
        for path in ("/admin/commercial/wallet", "/admin/commercial/ledger", "/admin/commercial/charges",
                     "/admin/commercial/orders", "/admin/commercial/plans", "/admin/commercial/account/export"):
            j = self.call("GET", path, token=self.tenant_token, quiet=True).json
            leaks += [path + k for k in walk_keys(j) if "upstream" in k.lower() or "profit" in k.lower()
                      or "multiplier" in k.lower()]
        self.expect(not leaks, "tenant endpoints show no upstream cost, profit or multiplier " + (str(leaks) if leaks else ""))
        data, errs = self.gql(self.tenant_token, """query { usageLogs(first: 10) { edges { node {
            modelID promptTokens completionTokens totalCost costPriceReferenceID costItems { itemCode subtotal } } } } }""",
                              project=self.project)
        nodes = [e["node"] for e in (data.get("usageLogs") or {}).get("edges", [])]
        self.log("  tenant usageLogs: " + short(json.dumps(nodes), 500))
        self.expect(not errs and len(nodes) == 2 and all(not n["totalCost"] and not n["costItems"] and not n["costPriceReferenceID"]
                                                        for n in nodes), "GraphQL usage logs hide the upstream cost from the tenant")
        data, errs = self.gql(self.tenant_token, """query { requests(first: 5) { edges { node {
            usageLogs(first: 1) { edges { node { totalCost costItems { subtotal } } } } } } } }""", project=self.project)
        nested = [u["node"] for e in (data.get("requests") or {}).get("edges", []) for u in e["node"]["usageLogs"]["edges"]]
        self.expect(not errs and nested and all(not n["totalCost"] and not n["costItems"] for n in nested),
                    "usage logs nested under requests hide the cost too")
        data, errs = self.gql(self.owner, "query { usageLogs(first: 10) { edges { node { totalCost } } } }")
        costs = [e["node"]["totalCost"] for e in (data.get("usageLogs") or {}).get("edges", [])]
        self.expect(costs and all(c and abs(c - 0.0216) < 1e-9 for c in costs), f"the owner sees the upstream cost {costs}")

    def step6_failure_paths(self):
        self.step("6 unpriced model, in-flight limit, estimated charges, debt")
        r = self.chat(self.key, "hello", model="smoke-unpriced")
        self.expect(r.status == 403 and r.err_code() == "model_not_priced", "unpriced model -> 403 model_not_priced")

        self.need(self.put_settings(max_inflight_per_user=1).status == 200, "max_inflight_per_user = 1")
        slow = {}
        t = threading.Thread(target=lambda: slow.setdefault("r", self.chat(self.key, "MODE:slow=3", quiet=True)))
        t.start()
        time.sleep(1)
        r = self.chat(self.key, "second while the first runs")
        self.expect(r.status == 429 and r.err_code() == "too_many_inflight" and r.headers.get("Retry-After") == "1",
                    "second concurrent call -> 429 too_many_inflight, Retry-After 1")
        t.join()
        self.expect(slow["r"].status == 200, "the slow call still finished -> 200")
        self.need(self.put_settings(max_inflight_per_user=0).status == 200, "max_inflight_per_user back to default")

        r = self.chat(self.key, "MODE:nousage plain")
        self.expect(r.status == 200 and not r.json.get("usage"), "call answered without usage -> 200")
        r = self.chat(self.key, "MODE:nousage stream", stream=True)
        self.expect(r.status == 200 and b"[DONE]" in r.body and b'"usage":{' not in r.body.replace(b" ", b""),
                    "stream finished without usage -> 200")
        r = self.chat(self.key, "MODE:cut stream", stream=True)
        self.expect(r.status == 200 and b"[DONE]" not in r.body, "stream cut off midway (no [DONE])")
        with self.db() as c:
            pend = c.execute("SELECT kind, status, retail_charge_micro FROM commercial_request_charges WHERE user_id = ?",
                             (self.tenant["id"],)).fetchall()
        self.log(f"  request charges right after the calls: {pend}")
        self.expect(len(pend) == 3 and all(p[0] == "estimate" and p[1] == "pending" and p[2] > 0 for p in pend),
                    "each of the three calls left a pending estimate")
        est = []
        deadline = time.time() + 20
        while len(est) < 3 and time.time() < deadline:
            time.sleep(1)
            est = [e for e in self.ledger(self.tenant_token)
                   if e["entry_type"] == "usage" and e.get("note", "").startswith("Estimated charge")]
        self.log("  estimate entries: " + short(json.dumps(est), 600))
        self.expect(len(est) == 3 and all(e["delta_micro"] < 0 for e in est), "all three charged by estimate after the grace period")
        with self.db() as c:
            left = c.execute("SELECT COUNT(*) FROM commercial_request_charges WHERE status = 'pending'").fetchone()[0]
        self.expect(left == 0, "no estimate left pending")
        self.expect_no_inflight(self.tenant_token)

        self.tenant_b, tok_b = self.register("tenant-b@example.com", "TenantB")
        self.tenant_b_token = tok_b
        _, self.key_b = self.api_key(tok_b, "smoke-key-b")
        self.topup(tok_b, 1)
        r = self.chat(self.key_b, "MODE:big", max_tokens=1)
        self.expect(r.status == 200, "a call whose usage far exceeds its reservation is answered -> 200")
        self.wait_ledger(tok_b, lambda e: e["entry_type"] == "usage", "usage charged in full")
        bal = self.wallet(tok_b)["wallet"]["balance_micro"]
        want = 1_000_000 - round((MOCK_PROMPT * 1.2 + MOCK_BIG_COMPLETION * 4.8))
        self.expect(bal == want, f"wallet in debt: {bal} micro (expected {want})")
        r = self.chat(self.key_b, "anything else")
        self.expect(r.status == 402 and r.err_code() == "insufficient_balance", "next call with the wallet in debt -> 402 insufficient_balance")
        self.expect_no_inflight(tok_b)
        alerts = [l.get("payload") for l in self.server_log_lines()
                  if l.get("message") == "commercial alert" and l.get("kind") == "wallet_negative"]
        self.expect(alerts == [{"balance_micro": want, "user_id": self.tenant_b["id"]}], f"wallet_negative alert raised: {alerts}")

    def step7_accounts(self):
        self.step("7 accounts: password change, revocation, MFA, email without SMTP")
        email = "tenant-b@example.com"
        r1 = self.signin(email, TENANT_PASSWORD)
        time.sleep(1.2)  # sessions are told apart by their sign-in second
        r2 = self.signin(email, TENANT_PASSWORD)
        self.need(r1.status == 200 and r2.status == 200, "two sessions signed in")
        old, cur = r1.json["token"], r2.json["token"]
        time.sleep(1.2)
        data, errs = self.gql(cur, "mutation($input: UpdateMyPasswordInput!) { updateMyPassword(input: $input) }",
                              {"input": {"oldPassword": TENANT_PASSWORD, "newPassword": NEW_PASSWORD}})
        self.need(not errs and data.get("updateMyPassword") is True, "password changed in the current session")
        self.expect(self.call("GET", "/admin/commercial/wallet", token=old).status == 401, "the other session -> 401")
        self.expect(self.call("GET", "/admin/commercial/wallet", token=cur).status == 200, "the current session survives")
        self.expect(self.call("GET", "/admin/commercial/wallet", token=self.tenant_b_token).status == 401,
                    "the sign-up session is gone too")
        self.expect(self.signin(email, TENANT_PASSWORD).status == 401, "the old password no longer signs in")

        time.sleep(1.2)
        r = self.call("POST", f"/admin/commercial/manage/users/{self.tenant_b['id']}/sessions/revoke", token=self.owner)
        self.expect(r.status == 200, "owner revokes the tenant's sessions")
        self.expect(self.call("GET", "/admin/commercial/wallet", token=cur).status == 401, "revoked session -> 401")
        r = self.signin(email, NEW_PASSWORD)
        self.need(r.status == 200, "the tenant signs in again with the new password")
        tok = r.json["token"]

        r = self.call("POST", "/admin/commercial/mfa/setup", {"password": NEW_PASSWORD}, token=tok)
        self.need(r.status == 200 and r.json.get("secret"), "MFA setup returns a secret")
        secret = r.json["secret"]
        r = self.call("POST", "/admin/commercial/mfa/enable", {"totp_code": self.next_totp(secret)}, token=tok)
        self.need(r.status == 200 and len(r.json.get("recovery_codes", [])) == 10, "MFA enabled with a TOTP code")
        recovery = r.json["recovery_codes"]
        r = self.signin(email, NEW_PASSWORD)
        self.expect(r.status == 401 and r.err_code() == "mfa_required", "password alone -> 401 mfa_required")
        valid = {totp(secret, int(time.time() // 30) + d) for d in (-1, 0, 1)}  # the server accepts one step either side
        r = self.signin(email, NEW_PASSWORD, totp_code="000000" if "000000" not in valid else "111111")
        self.expect(r.status == 401 and r.err_code() == "mfa_invalid", "wrong code -> 401 mfa_invalid")
        r = self.signin(email, NEW_PASSWORD, totp_code=self.next_totp(secret))
        self.expect(r.status == 200 and r.json.get("token"), "password + TOTP -> 200")
        r = self.signin(email, NEW_PASSWORD, recovery_code=recovery[0])
        self.expect(r.status == 200, "password + recovery code -> 200")
        r = self.signin(email, NEW_PASSWORD, recovery_code=recovery[0])
        self.expect(r.status == 401 and r.err_code() == "mfa_invalid", "a recovery code works once")

        r = self.call("GET", "/commercial/public/auth-config")
        self.expect(r.json.get("password_reset_enabled") is False, "auth-config: password reset off without SMTP")
        r = self.call("POST", "/commercial/public/email-code", {"email": email, "purpose": "reset_password"})
        self.expect(r.status == 503 and r.err_code() == "email_not_configured", "reset code without SMTP -> 503 email_not_configured")
        r = self.call("POST", "/commercial/auth/reset-password", {"email": email, "code": "123456", "new_password": "Another-pass-3"})
        self.expect(r.status == 503 and r.err_code() == "email_not_configured", "password reset without SMTP -> 503 email_not_configured")
        r = self.call("POST", "/commercial/public/email-code", {"email": "new@example.com", "purpose": "register"})
        self.expect(r.status == 400 and r.err_code() == "email_verification_disabled",
                    "sign-up code while email verification is off -> 400 email_verification_disabled")

    def step8_plans(self):
        self.step("8 plans")
        plan = {"slug": "smoke-basic", "name_zh": "冒烟基础", "name_en": "Smoke Basic", "price_micro": 1_000_000,
                "duration_days": 30, "daily_quota_micro": 20_000, "monthly_quota_micro": 50_000, "allowed_models": [],
                "enabled": True}
        r = self.call("POST", "/admin/commercial/manage/plans", plan, token=self.owner)
        self.need(r.status in (200, 201) and r.json.get("id"), "owner creates an enabled plan")
        plan_id = r.json["id"]
        r = self.call("POST", "/admin/commercial/manage/plans", dict(plan, slug="smoke-pro", name_en="Smoke Pro"), token=self.owner)
        self.need(r.status in (200, 201), "owner creates a second plan")
        other_id = r.json["id"]
        r = self.call("GET", "/admin/commercial/plans", token=self.tenant_token)
        self.expect(any(p["id"] == plan_id for p in r.json.get("items", [])), "tenant sees the plan")

        before = self.wallet(self.tenant_token)["wallet"]["balance_micro"]
        r = self.call("POST", f"/admin/commercial/plans/{plan_id}/subscribe", token=self.tenant_token)
        self.need(r.status == 200, "tenant buys the plan from the wallet")
        sub = r.json["subscription"]
        after = r.json["wallet"]["balance_micro"]
        self.expect(before - after == 1_000_000, "wallet paid $1")
        self.expect(any(e["entry_type"] == "plan_purchase" and e["delta_micro"] == -1_000_000 for e in self.ledger(self.tenant_token)),
                    "ledger: plan_purchase -1,000,000")

        r = self.chat(self.key, "on the plan")
        self.expect(r.status == 200, "call while on the plan -> 200")
        time.sleep(1)
        w = self.wallet(self.tenant_token)
        self.expect(w["wallet"]["balance_micro"] == after, "wallet untouched: the plan paid")
        self.expect(w["subscription"]["daily_used_micro"] == CALL_RETAIL_MICRO, "plan quota used: 3600 micro")
        r = self.call("GET", "/admin/commercial/charges?limit=1", token=self.tenant_token)
        self.expect(r.json["items"][0]["paid_from"] == "plan", "charges list: paid_from plan")
        for i in range(4):  # 5 x 3600 of the 20000 daily quota
            self.need(self.chat(self.key, f"on the plan {i}", quiet=True).status == 200, f"plan call {i + 2} -> 200")
        r = self.chat(self.key, "beyond the daily quota")
        self.expect(r.status == 200, "call past the daily quota -> 200")
        time.sleep(1)
        r = self.call("GET", "/admin/commercial/charges?limit=1", token=self.tenant_token)
        top = r.json["items"][0]
        self.expect((top["paid_from"], top["plan_paid_micro"], top["wallet_paid_micro"]) == ("plan+wallet", 2000, 1600),
                    "the call past the daily quota: plan pays the last 2000, the wallet 1600")
        w = self.wallet(self.tenant_token)
        self.expect(w["wallet"]["balance_micro"] == after - 1600 and w["subscription"]["daily_used_micro"] == 20_000,
                    "wallet -1600, daily quota used up")
        e = [x for x in self.ledger(self.tenant_token) if x["entry_type"] == "usage"][0]
        self.expect(e["delta_micro"] == -1600 and "[plan + wallet]" in e.get("note", ""), "ledger: usage -1600 [plan + wallet]")
        self.plan_id = plan_id

        r = self.call("POST", f"/admin/commercial/plans/{plan_id}/subscribe", token=self.tenant_token)
        self.expect(r.status == 200 and r.json["subscription"].get("renewed") is True, "buying it again renews it")
        if r.status == 200:
            exp0 = datetime.fromisoformat(sub["expires_at"].replace("Z", "+00:00"))
            exp1 = datetime.fromisoformat(r.json["subscription"]["expires_at"].replace("Z", "+00:00"))
            self.expect(abs((exp1 - exp0).total_seconds() - 30 * 86400) < 5, f"expiry moved 30 days: {exp0} -> {exp1}")
        bal = self.wallet(self.tenant_token)["wallet"]["balance_micro"]
        r = self.call("POST", f"/admin/commercial/plans/{other_id}/subscribe", token=self.tenant_token)
        self.expect(r.status == 409 and r.json.get("code") == "plan_switch_blocked", "another plan -> 409 plan_switch_blocked")
        self.expect(self.wallet(self.tenant_token)["wallet"]["balance_micro"] == bal, "no charge for the blocked switch")

    def step9_refunds(self):
        self.step("9 refunds")
        bal = self.wallet(self.tenant_token)["wallet"]["balance_micro"]
        r = self.call("POST", f"/admin/commercial/manage/orders/{self.topup_order}/refunds",
                      {"amount_micro": 2_000_000, "reason": "smoke partial refund"}, token=self.owner)
        self.expect(r.status == 200 and r.json.get("result") == "refunded" and r.json["order"]["status"] == "partially_refunded",
                    "sandbox refund of $2 -> refunded, order partially_refunded")
        self.expect(self.wallet(self.tenant_token)["wallet"]["balance_micro"] == bal - 2_000_000, "wallet -2,000,000")
        refund_entries = [e for e in self.ledger(self.tenant_token) if e["entry_type"] == "refund"]
        self.expect(len(refund_entries) == 1 and refund_entries[0]["delta_micro"] == -2_000_000, "ledger: refund -2,000,000")
        r = self.call("POST", f"/admin/commercial/manage/orders/{self.topup_order}/refunds",
                      {"reason": "the rest"}, token=self.owner)
        self.expect(r.status == 409 and r.err_code() == "insufficient_balance",
                    "refunding the remaining $8 exceeds the balance -> 409 insufficient_balance")
        bal = self.wallet(self.tenant_token)["wallet"]["balance_micro"]
        r = self.call("POST", f"/admin/commercial/manage/orders/{self.topup_order}/refunds",
                      {"amount_micro": 1_000_000, "reason": "refunded by bank transfer", "offline": True,
                       "provider_refund_id": "OFFLINE-SMOKE-1"}, token=self.owner)
        self.expect(r.status == 200 and r.json["refund"]["status"] == "succeeded" and r.json["refund"]["offline"] is True,
                    "offline refund of $1 recorded")
        self.expect(self.wallet(self.tenant_token)["wallet"]["balance_micro"] == bal - 1_000_000, "wallet -1,000,000")
        r = self.call("GET", f"/admin/commercial/manage/orders/{self.topup_order}/refunds", token=self.owner)
        self.expect(r.status == 200 and len(r.json["items"]) == 2 and r.json["order"]["refunded_micro"] == 3_000_000,
                    "order shows two refunds, 3,000,000 refunded")
        refunds = [e for e in self.ledger(self.tenant_token) if e["entry_type"] == "refund"]
        self.expect(sorted(e["delta_micro"] for e in refunds) == [-2_000_000, -1_000_000], "ledger: refunds -2,000,000 and -1,000,000")
        self.plan_refund_once()

    def plan_refund_once(self):
        self.log("  -- a plan is paid back once: by days left or through the gateway")
        for email, order_first in (("tenant-c@example.com", True), ("tenant-d@example.com", False)):
            user, tok = self.register(email, email.split("@")[0])
            r = self.call("POST", "/admin/commercial/orders", {"order_type": "plan", "plan_id": self.plan_id, "provider": "sandbox"},
                          token=tok)
            self.need(r.status == 201, "plan order created")
            order_no = r.json["order_no"]
            r = self.call("POST", f"/admin/commercial/orders/{order_no}/sandbox-pay", token=tok)
            self.need(r.status == 200 and r.json["order"].get("subscription_id"), "plan order paid, subscription started")
            cancel = f"/admin/commercial/manage/wallets/{user['id']}/subscription/cancel"
            refunds = f"/admin/commercial/manage/orders/{order_no}/refunds"
            if order_first:
                r = self.call("POST", refunds, {"amount_micro": 500_000, "reason": "smoke plan refund"}, token=self.owner)
                self.expect(r.status == 200 and r.json["refund"]["wallet_deducted_micro"] == 0, "gateway refund of half the plan order")
                r = self.call("POST", cancel, {"prorated_refund": True}, token=self.owner)
                self.expect(r.status == 409 and r.json.get("code") == "plan_payment_refunded",
                            "then a prorated cancel -> 409 plan_payment_refunded")
                r = self.call("POST", cancel, {"prorated_refund": False}, token=self.owner)
                self.expect(r.status == 200 and r.json["subscription"]["status"] == "cancelled" and r.json["refund_micro"] == 0,
                            "cancel without a refund still works")
                self.expect(self.wallet(tok)["wallet"]["balance_micro"] == 0, "the buyer's wallet was never touched")
            else:
                r = self.call("POST", cancel, {"prorated_refund": True}, token=self.owner)
                self.expect(r.status == 200 and 0 < r.json["refund_micro"] <= 1_000_000, "prorated cancel refunds the days left")
                refunded = r.json.get("refund_micro", 0)
                r = self.call("POST", refunds, {"reason": "smoke plan refund"}, token=self.owner)
                self.expect(r.status == 409 and r.err_code() == "order_not_refundable",
                            "then a gateway refund of the plan order -> 409 order_not_refundable")
                w = self.wallet(tok)["wallet"]["balance_micro"]
                self.expect(w == refunded, f"wallet holds the prorated refund only ({w} micro)")

    def step10_restart(self):
        self.step("10 restart")
        with self.db() as c:
            migrations = c.execute("SELECT version, applied_at FROM commercial_schema_migrations ORDER BY version").fetchall()
            wallets = c.execute("SELECT user_id, balance_micro FROM commercial_wallets ORDER BY user_id").fetchall()
            ledger_n = c.execute("SELECT COUNT(*) FROM commercial_ledger_entries").fetchone()[0]
        self.log(f"  before: {len(migrations)} migrations, wallets {wallets}, {ledger_n} ledger entries")
        # A pending estimate whose timer dies with the process: the reconcile job must charge it after the restart.
        r = self.chat(self.key, "MODE:nousage before restart")
        self.expect(r.status == 200, "call without usage just before the restart")
        self.stop(self.server)
        self.log(f"  gateway stopped (exit {self.server.returncode})")
        with self.db() as c:
            pending = c.execute("SELECT id FROM commercial_request_charges WHERE status = 'pending'").fetchall()
        self.expect(len(pending) == 1, "the estimate is still pending when the process stops")
        self.start_server("2")
        r = self.call("GET", "/admin/system/status")
        self.expect(r.json == {"isInitialized": True}, "still initialized")
        self.expect(self.call("GET", "/admin/commercial/manage/settings", token=self.owner, quiet=True).status == 200,
                    "the owner's session survives the restart")
        r = self.signin(OWNER_EMAIL, OWNER_PASSWORD)
        self.expect(r.status == 200, "owner signs in after the restart")
        with self.db() as c:
            migrations2 = c.execute("SELECT version, applied_at FROM commercial_schema_migrations ORDER BY version").fetchall()
        self.expect(migrations2 == migrations, f"migrations untouched ({len(migrations2)} rows, same applied_at)")
        names = [l.get("name") for l in self.server_log_lines() if l.get("message") == "scheduler: registered task"]
        self.expect("commercial-orders" in names, "order job registered (scheduler: registered task commercial-orders)")
        status = None
        deadline = time.time() + 30
        while pending and status != "charged" and time.time() < deadline:
            time.sleep(1)
            with self.db() as c:
                status = c.execute("SELECT status FROM commercial_request_charges WHERE id = ?", pending[0]).fetchone()[0]
        self.expect(status == "charged", "the reconcile job charged the estimate left by the old process")
        with self.db() as c:
            job = c.execute("SELECT name, holder, updated_at FROM commercial_job_state WHERE name = 'reconcile'").fetchall()
            wallets2 = c.execute("SELECT user_id, balance_micro FROM commercial_wallets ORDER BY user_id").fetchall()
        self.log(f"  job state: {job}")
        self.expect(bool(job), "reconcile job ran after the restart")
        changed = [(a, b) for a, b in zip(wallets, wallets2) if a != b]
        self.expect(len(wallets2) == len(wallets) and all(a[0] == self.tenant["id"] for a, _ in changed),
                    f"balances kept across the restart (changed only by the estimate: {changed})")
        self.check_error_logs()

    def check_error_logs(self):
        # Expected ERROR lines: access logs of the 4xx answers above and of the two 503 email_not_configured, and the
        # stream the mock cut off. Anything else, a 5xx above all, is a finding.
        smtp_503 = {"/commercial/public/email-code", "/commercial/auth/reset-password"}

        def expected(l):
            if l.get("message") == "[ACCESS]":
                return l.get("status", 500) < 500 or (l.get("status") == 503 and l.get("path") in smtp_503)
            return l.get("message") == "Stream ended without terminal event, reporting incomplete stream to client"

        unexpected = [f"{p.name}: {l.get('message')} {l.get('status', '')} {l.get('path', '')} {l.get('error', '')}"
                      for p in sorted(self.work.glob("server-*.log")) for l in self.server_log_lines(p)
                      if l.get("level") in ("ERROR", "FATAL", "PANIC", "DPANIC") and not expected(l)]
        self.expect(not unexpected, "no unexpected ERROR in the server logs " + short(str(unexpected), 600))

    def run(self):
        steps = [self.step1_config, self.step2_init_and_signin, self.step3_owner_setup, self.step4_signup_topup,
                 self.step5_metered_calls, self.step6_failure_paths, self.step7_accounts, self.step8_plans,
                 self.step9_refunds, self.step10_restart]
        try:
            for s in steps:
                s()
        except Failed as e:
            self.log(f"  ABORT: {e}")
        except Exception as e:  # report and still clean up
            self.log(f"  ABORT: {type(e).__name__}: {e}")
            self.failures.append(f"crash: {e}")
        finally:
            self.stop(self.server)
            self.stop(self.mock, 5)
        self.log("")
        self.log(f"{self.checks} checks, {len(self.failures)} failed")
        for f in self.failures:
            self.log("  - " + f)
        return 0 if not self.failures else 1


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--binary", required=True, help="gateway binary built from ./cmd/axonhub")
    ap.add_argument("--workdir", required=True, help="empty or missing directory for config, database and logs")
    ap.add_argument("--port", type=int, default=18090)
    ap.add_argument("--mock-port", type=int, default=18091)
    ap.add_argument("--keep", action="store_true", help="keep the work dir after a passing run")
    args = ap.parse_args()
    work = Path(args.workdir)
    if work.exists() and any(work.iterdir()):
        sys.exit(f"{work} is not empty")
    work.mkdir(parents=True, exist_ok=True)
    smoke = Smoke(args)
    rc = smoke.run()
    if rc == 0 and not args.keep:
        for p in sorted(work.rglob("*"), reverse=True):
            p.unlink() if p.is_file() else p.rmdir()
        work.rmdir()
    elif rc:
        print(f"work dir kept for inspection: {work}")
    sys.exit(rc)


if __name__ == "__main__":
    main()
