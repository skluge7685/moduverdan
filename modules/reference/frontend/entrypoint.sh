#!/bin/sh
set -eu

: "${GATEWAY_ORIGIN:?GATEWAY_ORIGIN must be set}"
: "${SHELL_ORIGIN:?SHELL_ORIGIN must be set}"

mkdir -p /tmp/conf.d
envsubst '${GATEWAY_ORIGIN} ${SHELL_ORIGIN}' < /etc/nginx/templates/default.conf.template > /tmp/conf.d/default.conf
exec nginx -e /dev/stderr -g 'daemon off;'
