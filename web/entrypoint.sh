#!/bin/sh
set -eu

: "${MODULE_FRONTEND_ORIGIN:?MODULE_FRONTEND_ORIGIN must be set}"

# The origin ends up in a response header, so only a plain origin is accepted.
if ! printf '%s' "$MODULE_FRONTEND_ORIGIN" | grep -Eq '^https?://[A-Za-z0-9.-]+(:[0-9]{1,5})?$'; then
  echo "MODULE_FRONTEND_ORIGIN must look like https://host[:port]: $MODULE_FRONTEND_ORIGIN" >&2
  exit 1
fi

mkdir -p /tmp/conf.d
envsubst '${MODULE_FRONTEND_ORIGIN}' < /etc/nginx/templates/default.conf.template > /tmp/conf.d/default.conf
exec nginx -e /dev/stderr -g 'daemon off;'
