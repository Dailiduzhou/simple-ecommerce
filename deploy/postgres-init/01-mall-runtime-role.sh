#!/bin/sh
# The postgres image's entrypoint runs this once, when the data volume is first
# initialised (docker-entrypoint-initdb.d). It creates the DML-only account the
# application connects with. Schema changes stay with the migration DSN, whose
# owner is the superuser below, and tables that account creates later are
# granted automatically. For an existing data volume run the same statements
# by hand; see deploy/README.md.
#
# The entrypoint executes the file when it has the executable bit, and sources
# it otherwise, so the script must work both ways: no `set`/`exit`, and
# environment variables only.
: "${POSTGRES_USER:?}" "${POSTGRES_DB:?}"
: "${MALL_DATABASE_USER:?set MALL_DATABASE_USER}" "${MALL_DATABASE_PASSWORD:?set MALL_DATABASE_PASSWORD}"

psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" \
  -v app_role="$MALL_DATABASE_USER" -v app_password="$MALL_DATABASE_PASSWORD" \
  -v owner="$POSTGRES_USER" -v db="$POSTGRES_DB" <<'EOSQL'
CREATE ROLE :"app_role" LOGIN PASSWORD :'app_password' NOSUPERUSER NOCREATEDB NOCREATEROLE;
GRANT CONNECT ON DATABASE :"db" TO :"app_role";
GRANT USAGE ON SCHEMA public TO :"app_role";
ALTER DEFAULT PRIVILEGES FOR ROLE :"owner" IN SCHEMA public
  GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO :"app_role";
ALTER DEFAULT PRIVILEGES FOR ROLE :"owner" IN SCHEMA public
  GRANT USAGE, SELECT ON SEQUENCES TO :"app_role";
EOSQL
