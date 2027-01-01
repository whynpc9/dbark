//go:build oceanbase && linux

package main_test

import "testing"

func (s oceanSuite) backpressure(t *testing.T) {
	db := s.sourceDB(t)
	if s.source == "sqlserver" {
		db.SQL(t, `USE dbark8
DROP TABLE dbo.sale30,dbo.empty30
CREATE TABLE dbo.wide30(id int PRIMARY KEY,memo varbinary(7168) NOT NULL)
INSERT INTO dbo.wide30 SELECT TOP (16384) ROW_NUMBER() OVER(ORDER BY (SELECT NULL)),CONVERT(varbinary(7168),REPLICATE('x',7168))
 FROM sys.all_objects a CROSS JOIN sys.all_objects b`)
	} else {
		db.SQL(t, `DROP TABLE src.sale30,src.empty30;
CREATE TABLE src.wide30(id int PRIMARY KEY,memo varchar(7168) NOT NULL);
INSERT INTO src.wide30 SELECT i,repeat('x',7168) FROM generate_series(1,16384) i;
GRANT SELECT ON src.wide30 TO reader25;`)
	}
	f := s.fixture(t, db)
	f.migration(t).pressure(t, true, s.fault, s.proxy(t), func(chunk string) string {
		return s.sql(t, f, "SELECT CONCAT_WS('|',COUNT(*),COALESCE(SUM(row_qty),0),COUNT(IF(chunk_id='"+chunk+"',1,NULL))) FROM chunk_receipts")
	}, func() string { return s.sql(t, f, "SELECT COUNT(*) FROM wide30 WHERE OCTET_LENGTH(memo)=7168") })
}
