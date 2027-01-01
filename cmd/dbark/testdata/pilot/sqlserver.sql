-- Only in an empty, disposable SQL Server. The harness supplies the seed.
CREATE DATABASE dbark8
GO
USE dbark8
SET ANSI_NULLS ON
SET QUOTED_IDENTIFIER ON
SET ANSI_PADDING ON
SET ANSI_WARNINGS ON
SET ARITHABORT ON
SET CONCAT_NULL_YIELDS_NULL ON
SET NUMERIC_ROUNDABORT OFF
GO
CREATE SEQUENCE dbo.ticket24 AS INT START WITH 701 INCREMENT BY 1 NO CACHE
CREATE TABLE dbo.client24 (
    id INT IDENTITY(41,1) PRIMARY KEY,
    tenant INT NOT NULL, code INT NOT NULL,
    CONSTRAINT uq24 UNIQUE(tenant,code))
CREATE TABLE dbo.bill24 (
    id INT PRIMARY KEY CONSTRAINT df24 DEFAULT NEXT VALUE FOR dbo.ticket24,
    tenant INT NOT NULL, code INT NOT NULL,
    units INT NOT NULL, price INT NOT NULL, extended AS units * price,
    amount DECIMAL(38,8), stamp DATETIME2(7), label NVARCHAR(40), payload VARBINARY(8),
    qty INT, factor INT,
    CONSTRAINT fk24 FOREIGN KEY(tenant,code) REFERENCES dbo.client24(tenant,code),
    CONSTRAINT ck24 CHECK(units>0 AND price>0))
CREATE TABLE dbo.heap24 (n INT, raw24 VARBINARY(4))
CREATE TABLE dbo.empty24 (id INT PRIMARY KEY)
INSERT dbo.client24(tenant,code) VALUES(7,1)
INSERT dbo.client24(tenant,code) VALUES(8,1)

-- Three successive Park-Miller values determine units in [1,9].
DECLARE @s BIGINT = {{seed}}
SET @s = @s * 48271 % 2147483647
INSERT dbo.bill24(tenant,code,units,price,amount,stamp,label,payload,qty,factor)
VALUES(7,1,1+@s%9,11,-123456789012345678901234567890.12345678,
       '2024-02-29T23:59:59.1234567',N'中文🧪é  ',0x00FF0100,-2147483648,0)
SET @s = @s * 48271 % 2147483647
INSERT dbo.bill24(tenant,code,units,price,amount,stamp,label,payload,qty,factor)
VALUES(7,1,1+@s%9,19,0.00000001,'2000-01-01T00:00:00',N'',0x,7,3)
SET @s = @s * 48271 % 2147483647
INSERT dbo.bill24(tenant,code,units,price)
VALUES(8,1,1+@s%9,7)
INSERT dbo.heap24 VALUES(708824913,0xFF00),(708824913,0xFF00),(NULL,NULL),(NULL,NULL),(0,0x)
GO
CREATE VIEW dbo.lines24 AS
 SELECT b.id,c.id AS client_id,b.extended,
        -(b.qty) * b.factor AS m, -(b.qty) / b.units AS d, -(b.qty) % b.units AS r
 FROM dbo.bill24 b JOIN dbo.client24 c ON b.tenant=c.tenant AND b.code=c.code
GO
CREATE VIEW dbo.totals24 AS
 SELECT client_id,COUNT(*) AS n,SUM(extended) AS total FROM dbo.lines24 GROUP BY client_id
GO
CREATE VIEW dbo.echo24 AS SELECT h.* FROM dbo.heap24 h
GO

-- The negative controls stay in the database during the successful run.
CREATE SCHEMA rejected
GO
CREATE FUNCTION rejected.fn24(@i INT) RETURNS INT AS BEGIN RETURN @i+1 END
GO
CREATE TABLE rejected.client24 (id INT PRIMARY KEY)
CREATE TABLE rejected.composite24 (a INT,b INT,PRIMARY KEY(a,b))
CREATE TABLE rejected.large24 (id INT PRIMARY KEY, payload VARBINARY(MAX))
INSERT rejected.large24 VALUES(1,CONVERT(VARBINARY(MAX),REPLICATE(CAST('X' AS VARCHAR(MAX)),16777217)))
CREATE TABLE rejected.uses24 (
    id INT PRIMARY KEY, label NVARCHAR(40) COLLATE Latin1_General_100_CI_AI_SC,
    n INT CONSTRAINT df_fn24 DEFAULT (rejected.fn24(1)),
    CONSTRAINT ck_fn24 CHECK(rejected.fn24(n)>0))
CREATE UNIQUE INDEX ix_bad24 ON rejected.uses24(label,id) WHERE label IS NOT NULL
GO
CREATE VIEW rejected.v_fn24 AS SELECT rejected.fn24(id) AS value24 FROM rejected.uses24
GO
