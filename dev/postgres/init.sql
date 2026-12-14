CREATE ROLE platform LOGIN PASSWORD 'platform-local-password';
CREATE ROLE reference LOGIN PASSWORD 'reference-local-password';

-- The database name comes from the application name, so it is never spelled out here.
DO $$
BEGIN
    EXECUTE format('REVOKE ALL ON DATABASE %I FROM PUBLIC', current_database());
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO platform, reference', current_database());
END
$$;

CREATE SCHEMA platform AUTHORIZATION platform;
CREATE SCHEMA reference AUTHORIZATION reference;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
