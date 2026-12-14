{{- define "data.dbName" -}}
{{- default (replace "-" "_" .Values.global.appName) .Values.database.name -}}
{{- end }}

{{/* The realm shipped with the repository, filled in for this installation. */}}
{{- define "data.realm" -}}
{{- $app := required "global.appName must be set" .Values.global.appName -}}
{{- $display := required "global.displayName must be set" .Values.global.displayName -}}
{{- $app_host := include "moduverdan-lib.host" (dict "root" . "role" "app") -}}
{{- $modules_host := include "moduverdan-lib.host" (dict "root" . "role" "modules") -}}
{{- $text := .Files.Get "files/realm.template.json"
      | replace "@APP_NAME@" $app
      | replace "@APP_DISPLAY_NAME@" $display
      | replace "@CLIENT_SECRET@" "${KEYCLOAK_CLIENT_SECRET}"
      | replace "@OIDC_REDIRECT_URL@" (printf "https://%s/auth/callback" $app_host)
      | replace "@PUBLIC_ORIGIN@" (printf "https://%s" $app_host)
      | replace "@MODULE_FRONTEND_ORIGIN@" (printf "https://%s" $modules_host) -}}
{{- $realm := fromJson $text -}}
{{- $_ := set $realm "sslRequired" "external" -}}
{{- $_ := set $realm "displayName" $display -}}
{{- if not .Values.keycloak.demoUsers.enabled -}}
{{- $_ := set $realm "users" (list) -}}
{{- end -}}
{{- toPrettyJson $realm -}}
{{- end }}
