# Production Keycloak image. The build options the chart relies on are fixed here, so the pods start with
# `start --optimized` and never augment the server at start-up. That lets them run with a read-only root
# file system. The version must match the release the realm template was written for.
ARG KEYCLOAK_VERSION=26.0.7
FROM quay.io/keycloak/keycloak:${KEYCLOAK_VERSION} AS builder
ENV KC_DB=postgres \
    KC_CACHE=ispn \
    KC_CACHE_STACK=kubernetes \
    KC_HEALTH_ENABLED=true \
    KC_METRICS_ENABLED=false
RUN /opt/keycloak/bin/kc.sh build

FROM quay.io/keycloak/keycloak:${KEYCLOAK_VERSION}
COPY --from=builder /opt/keycloak/ /opt/keycloak/
ENTRYPOINT ["/opt/keycloak/bin/kc.sh"]
