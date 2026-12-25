package inventory

import (
	"testing"

	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/stretchr/testify/require"
)

func TestPostgresUsesTheSSLModeOfTheConfig(t *testing.T) {
	db := &conf.Database{Host: "db", User: "u", Password: "p", Name: "n", Port: 5432}
	require.Equal(t, "host=db user=u password=p dbname=n port=5432 sslmode=disable", postgresSource(db))
	db.SSLMode = "verify-full sslrootcert=/ca.pem"
	require.Equal(t, "host=db user=u password=p dbname=n port=5432 sslmode=verify-full sslrootcert=/ca.pem", postgresSource(db))
	// The driver refuses these two, and the server would not start.
	for _, mode := range []string{"allow", "prefer"} {
		db.SSLMode = mode
		require.Equal(t, "host=db user=u password=p dbname=n port=5432 sslmode=disable", postgresSource(db))
	}
}
