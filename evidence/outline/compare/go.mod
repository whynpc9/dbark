module github.com/whynpc9/dbark/evidence/outline/compare

go 1.27

require (
	github.com/antlr4-go/antlr/v4 v4.13.1
	github.com/bytebase/omni v0.0.0-20261231092601-e5ae4bea633d
	github.com/bytebase/parser v0.0.0-20260417075056-57b6ef7a2640
	github.com/ha1tch/tsqlparser v0.6.1
	github.com/pganalyze/pg_query_go/v6 v6.2.5
	github.com/wasilibs/go-pgquery v0.0.0-20261224024513-1076f2164d90
	github.com/whynpc9/dbark v0.0.0
)

require (
	github.com/tetratelabs/wazero v1.12.0 // indirect
	github.com/wasilibs/wazero-helpers v0.0.0-20250123031827-cd30c44769bb // indirect
	golang.org/x/exp v0.0.0-20250408133849-7e4ce0ab07d0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

replace (
	github.com/antlr4-go/antlr/v4 => github.com/bytebase/antlr/v4 v4.0.0-20240827034948-8c385f108920
	github.com/whynpc9/dbark => ../../..
)
