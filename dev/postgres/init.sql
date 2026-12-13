CREATE ROLE platform LOGIN PASSWORD 'platform-local-password';
CREATE ROLE reference LOGIN PASSWORD 'reference-local-password';

REVOKE ALL ON DATABASE moduverdan FROM PUBLIC;
GRANT CONNECT ON DATABASE moduverdan TO platform, reference;

CREATE SCHEMA platform AUTHORIZATION platform;
CREATE SCHEMA reference AUTHORIZATION reference;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
