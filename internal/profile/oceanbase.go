package profile

// Keep the offline planner and both tagged clients on the tested driver.
var OceanBaseDriver = Driver{
	Module: "github.com/go-sql-driver/mysql", Version: "v1.11.0",
	SHA256: "8dec3a0e7bf03757224eefc6131683193ee0c5547be60118ea43d1382caf7a41",
	Sum:    "h1:0dFnuu2mR7g+8Smo/rL18y1WnTLgVrHttzSahf20Gb4=",
}

const (
	OceanBaseConnections = 5 // one controller and four transaction slots
	OceanBaseMode        = "ANSI_QUOTES,NO_BACKSLASH_ESCAPES,STRICT_ALL_TABLES,NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO,NO_ENGINE_SUBSTITUTION"
	OceanBaseIdentifiers = 64
	OceanBaseIndexBytes  = 16384
	OceanBasePrecision   = 65
	OceanBaseScale       = 30
)
