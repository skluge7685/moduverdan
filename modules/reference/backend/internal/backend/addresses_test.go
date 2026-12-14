package backend

import "testing"

func TestValidateAddressesAcceptsServiceNames(t *testing.T) {
	if err := ValidateAddresses("postgres://reference:p@postgres-rw.platform.svc/db", "nats://nats-0.platform.svc:4222, nats://nats-1.platform.svc:4222"); err != nil {
		t.Fatal(err)
	}
}

func TestValidateAddressesRefusesMachineLocalOrMissingAddresses(t *testing.T) {
	const database, nats = "postgres://reference:p@postgres-rw.platform.svc/db", "nats://nats.platform.svc:4222"
	for name, test := range map[string][2]string{
		"NATS missing":             {database, ""},
		"localhost database":       {"postgres://reference:p@localhost/db", nats},
		"subdomain of localhost":   {"postgres://reference:p@db.localhost/db", nats},
		"IP database":              {"postgres://reference:p@10.0.0.4/db", nats},
		"loopback NATS":            {database, "nats://127.0.0.1:4222"},
		"IP in a NATS server list": {database, "nats://nats.platform.svc:4222,nats://[::1]:4222"},
		"database without a host":  {"postgres:///db", nats},
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidateAddresses(test[0], test[1]); err == nil {
				t.Fatal("this configuration must be refused")
			}
		})
	}
}
