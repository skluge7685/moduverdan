#!/bin/sh
set -eu

: "${GATEWAY_ORIGIN:?GATEWAY_ORIGIN must be set}"
: "${SHELL_ORIGIN:?SHELL_ORIGIN must be set}"

# The origins end up in a script and a header, so only plain origins are accepted.
for origin in "$GATEWAY_ORIGIN" "$SHELL_ORIGIN"; do
  if ! printf '%s' "$origin" | grep -Eq '^https?://[A-Za-z0-9.-]+(:[0-9]{1,5})?$'; then
    echo "origin must look like https://host[:port]: $origin" >&2
    exit 1
  fi
done

printf 'window.__MODULE_CONFIG__ = { apiUrl: "%s", loginUrl: "%s/auth/login" }\n' \
  "$GATEWAY_ORIGIN" "$SHELL_ORIGIN" > /tmp/config.js
mkdir -p /tmp/conf.d
envsubst '${GATEWAY_ORIGIN} ${SHELL_ORIGIN}' < /etc/nginx/templates/default.conf.template > /tmp/conf.d/default.conf
exec nginx -e /dev/stderr -g 'daemon off;'
