#!/usr/bin/env bash
# One-time Let's Encrypt setup for docker-compose.prod.yml (certbot webroot mode).
#
#   ./init-letsencrypt.sh api.example.com ops@example.com [extra.example.com ...]
#
# nginx will not start while its 443 block points at a missing certificate, so
# this starts it with a throwaway self-signed one, has certbot fetch the real
# certificate through the webroot nginx serves on port 80, and reloads nginx.
# Renewals then run in the certbot service. The DNS record of every domain must
# already point at this host, with ports 80 and 443 open.
# STAGING=1 uses the Let's Encrypt staging CA (untrusted certificate, no rate limits).
set -euo pipefail

if [ $# -lt 2 ]; then
  echo "usage: $0 <domain> <email> [extra-domain ...]" >&2
  exit 2
fi
email=$2
domains=("$1" "${@:3}")

cd "$(dirname "$0")"
compose=(docker compose -f docker-compose.prod.yml)
live=/etc/letsencrypt/live/ai-routers
self_signed="mkdir -p $live && openssl req -x509 -nodes -newkey rsa:2048 -days 1 -subj /CN=localhost -keyout $live/privkey.pem -out $live/fullchain.pem"

if [ -e certbot/conf/renewal/ai-routers.conf ]; then
  echo "A certificate is already managed by certbot; the certbot service renews it."
  exit 0
fi

echo "==> Creating a temporary self-signed certificate"
"${compose[@]}" run --rm --no-deps --entrypoint sh certbot -c "$self_signed"

echo "==> Starting the stack"
"${compose[@]}" up -d nginx
# nginx may be waiting out a restart back-off from an earlier start without a certificate.
"${compose[@]}" restart nginx

echo "==> Requesting the certificate"
"${compose[@]}" run --rm --no-deps --entrypoint sh certbot -c "rm -rf $live"
domain_args=()
for d in "${domains[@]}"; do
  domain_args+=(-d "$d")
done
if ! "${compose[@]}" run --rm --no-deps --entrypoint certbot certbot certonly \
  --webroot -w /var/www/certbot --cert-name ai-routers \
  --email "$email" --agree-tos --no-eff-email --non-interactive \
  ${STAGING:+--staging} "${domain_args[@]}"; then
  # Put the placeholder back so nginx can still restart; fix DNS/ports and rerun.
  "${compose[@]}" run --rm --no-deps --entrypoint sh certbot -c "$self_signed"
  echo "certbot failed; check DNS and ports 80/443, then rerun this script." >&2
  exit 1
fi

echo "==> Reloading nginx"
"${compose[@]}" exec nginx nginx -s reload
echo "HTTPS is ready: https://${domains[0]}"
