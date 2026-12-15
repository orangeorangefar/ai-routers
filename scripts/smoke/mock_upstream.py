#!/usr/bin/env python3
"""OpenAI-compatible mock upstream for the commercial smoke test (scripts/smoke/smoke.py).

Usage:
    python3 scripts/smoke/mock_upstream.py [--port 18091]   (--port 0 picks a free port and prints it)

Serves GET /v1/models and POST /v1/chat/completions, plain and stream=true (SSE whose last
chunk before [DONE] carries usage). The last user message picks the behaviour:
    MODE:nousage  answer without usage (plain and stream)
    MODE:cut      stream a few chunks, then drop the connection (no usage, no [DONE])
    MODE:slow=N   wait N seconds before answering
    MODE:big      report 2,000,000 completion tokens, far more than any max_tokens the caller set
Usage is fixed so charges can be checked exactly: prompt 1000, completion 500 tokens.
Every request is appended to the log printed by GET /_requests (DELETE clears it).
"""

import argparse
import json
import re
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PROMPT_TOKENS = 1000
COMPLETION_TOKENS = 500
BIG_COMPLETION_TOKENS = 2_000_000
SEEN = []
SEEN_LOCK = threading.Lock()


def usage(completion=COMPLETION_TOKENS):
    return {
        "prompt_tokens": PROMPT_TOKENS,
        "completion_tokens": completion,
        "total_tokens": PROMPT_TOKENS + completion,
    }


def last_user_text(body):
    for msg in reversed(body.get("messages") or []):
        content = msg.get("content")
        if isinstance(content, list):
            content = " ".join(p.get("text", "") for p in content if isinstance(p, dict))
        if isinstance(content, str):
            return content
    return ""


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):  # keep the smoke log readable
        pass

    def send_json(self, status, obj):
        data = json.dumps(obj).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if self.path.startswith("/v1/models"):
            self.send_json(200, {"object": "list", "data": [
                {"id": m, "object": "model", "owned_by": "smoke"}
                for m in ("smoke-chat", "smoke-unpriced")]})
        elif self.path == "/_requests":
            with SEEN_LOCK:
                self.send_json(200, {"requests": list(SEEN)})
        else:
            self.send_json(404, {"error": {"message": "not found"}})

    def do_DELETE(self):
        with SEEN_LOCK:
            SEEN.clear()
        self.send_json(200, {"ok": True})

    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length) if length else b""
        try:
            body = json.loads(raw or b"{}")
        except ValueError:
            self.send_json(400, {"error": {"message": "bad json"}})
            return
        if not self.path.startswith("/v1/chat/completions"):
            self.send_json(404, {"error": {"message": "not found"}})
            return
        text = last_user_text(body)
        with SEEN_LOCK:
            SEEN.append({"model": body.get("model"), "stream": bool(body.get("stream")), "text": text[:200],
                         "authorization": bool(self.headers.get("Authorization"))})
        m = re.search(r"MODE:slow=(\d+(?:\.\d+)?)", text)
        if m:
            time.sleep(float(m.group(1)))
        no_usage = "MODE:nousage" in text
        cut = "MODE:cut" in text
        completion = BIG_COMPLETION_TOKENS if "MODE:big" in text else COMPLETION_TOKENS
        model = body.get("model") or "smoke-chat"
        created = int(time.time())
        if not body.get("stream"):
            resp = {
                "id": "chatcmpl-smoke", "object": "chat.completion", "created": created, "model": model,
                "choices": [{"index": 0, "finish_reason": "stop",
                             "message": {"role": "assistant", "content": "pong from the smoke mock"}}],
            }
            if not no_usage:
                resp["usage"] = usage(completion)
            self.send_json(200, resp)
            return

        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Connection", "close")
        self.end_headers()

        def chunk(delta, finish=None, with_usage=False):
            obj = {"id": "chatcmpl-smoke", "object": "chat.completion.chunk", "created": created, "model": model,
                   "choices": [{"index": 0, "delta": delta, "finish_reason": finish}]}
            if with_usage:
                obj["choices"] = []
                obj["usage"] = usage(completion)
            self.wfile.write(b"data: " + json.dumps(obj).encode() + b"\n\n")
            self.wfile.flush()

        chunk({"role": "assistant", "content": ""})
        for word in ("pong ", "from ", "the ", "smoke ", "mock"):
            chunk({"content": word})
            time.sleep(0.02)
            if cut and word == "the ":
                self.close_connection = True
                try:
                    self.connection.shutdown(2)
                except OSError:
                    pass
                return
        chunk({}, finish="stop")
        if not no_usage:
            chunk({}, with_usage=True)
        self.wfile.write(b"data: [DONE]\n\n")
        self.wfile.flush()
        self.close_connection = True


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--port", type=int, default=18091)
    args = ap.parse_args()
    srv = ThreadingHTTPServer(("127.0.0.1", args.port), Handler)
    srv.daemon_threads = True
    # --port 0 picks a free port; frontend/tests/commercial.utils.ts reads it from this line.
    print(f"mock upstream on 127.0.0.1:{srv.server_address[1]}", flush=True)
    srv.serve_forever()


if __name__ == "__main__":
    main()
