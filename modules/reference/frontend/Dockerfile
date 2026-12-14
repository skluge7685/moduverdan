FROM node:22.24.0-alpine3.25 AS build
WORKDIR /app
COPY modules/reference/frontend/package.json modules/reference/frontend/package-lock.json ./
RUN npm ci
COPY modules/reference/frontend/ ./
RUN npm run build

FROM alpine:3.24
RUN apk upgrade --no-cache && apk add --no-cache nginx gettext-envsubst && rm -f /var/log/apk.log
COPY modules/reference/frontend/nginx-main.conf /etc/nginx/nginx.conf
COPY modules/reference/frontend/nginx.conf /etc/nginx/templates/default.conf.template
COPY --chmod=0755 modules/reference/frontend/entrypoint.sh /entrypoint.sh
COPY --from=build /app/dist /usr/share/nginx/html
USER nginx
EXPOSE 8080
ENTRYPOINT ["/entrypoint.sh"]
