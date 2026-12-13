FROM node:22.24.0-alpine3.25 AS build
WORKDIR /app
COPY modules/reference/frontend/package.json modules/reference/frontend/package-lock.json ./
RUN npm ci
COPY modules/reference/frontend/ ./
ARG VITE_GATEWAY_API_URL
ARG VITE_SHELL_LOGIN_URL
RUN test -n "$VITE_GATEWAY_API_URL" && test -n "$VITE_SHELL_LOGIN_URL"
ENV VITE_GATEWAY_API_URL=$VITE_GATEWAY_API_URL
ENV VITE_SHELL_LOGIN_URL=$VITE_SHELL_LOGIN_URL
RUN npm run build

FROM alpine:3.24
RUN apk upgrade --no-cache && apk add --no-cache nginx gettext-envsubst && rm -f /var/log/apk.log
COPY modules/reference/frontend/nginx-main.conf /etc/nginx/nginx.conf
COPY modules/reference/frontend/nginx.conf /etc/nginx/templates/default.conf.template
COPY --chmod=0755 modules/reference/frontend/entrypoint.sh /entrypoint.sh
COPY --from=build /app/dist /usr/share/nginx/html
ENV GATEWAY_ORIGIN=http://localhost:8080 SHELL_ORIGIN=http://localhost:5173
USER nginx
EXPOSE 8080
ENTRYPOINT ["/entrypoint.sh"]
