module github.com/moduverdan/moduverdan

go 1.26.0

toolchain go1.27.5

require (
	github.com/coreos/go-oidc/v3 v3.14.1
	github.com/jackc/pgx/v5 v5.9.2
	github.com/moduverdan/moduverdan/contracts/node-auth v1.0.0
	github.com/nats-io/nats.go v1.56.0
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.2
	golang.org/x/oauth2 v0.28.0
)

replace github.com/moduverdan/moduverdan/contracts/node-auth => ../../contracts/node-auth

require (
	github.com/go-jose/go-jose/v4 v4.1.6 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.2 // indirect
	github.com/klauspost/compress v1.20.5 // indirect
	github.com/nats-io/nkeys v0.4.16 // indirect
	github.com/nats-io/nuid v1.0.1 // indirect
	golang.org/x/crypto v0.57.0 // indirect
	golang.org/x/sync v0.23.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.42.0 // indirect
)
