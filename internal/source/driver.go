package source

import "github.com/whynpc9/dbark/internal/profile"

const (
	Postgres  = "postgresql"
	SQLServer = "sqlserver"
)

// SHA256 is over the versioned Go module zip, not the Go directory checksum.
var drivers = map[string]profile.Driver{
	Postgres: {
		Module: "github.com/jackc/pgx/v5", Version: "v5.14.1",
		SHA256: "29c05af28e1a75e7d02e892c66dff34d48b37727e873096412cd0a3af5326f1e",
		Sum:    "h1:9d8C8r51W0ehTV8b2CcssGzmSZxBMR0lUxgmFpGvVOI=",
	},
	SQLServer: {
		Module: "github.com/microsoft/go-mssqldb", Version: "v1.12.0",
		SHA256: "26985297e82b779034c333c55fd76deb4a80addc9d3432f9cfc32bc166536468",
		Sum:    "h1:Jwg/8jz2MKlFOYf4Oj7wMOQuTpCLrP4PIx0aINasMfw=",
	},
}

func Driver(kind string) (profile.Driver, bool) {
	d, ok := drivers[kind]
	return d, ok
}
