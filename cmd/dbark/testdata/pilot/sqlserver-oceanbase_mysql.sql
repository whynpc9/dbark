-- Disposable SQL Server database, recreated for each acceptance run.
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
CREATE TABLE dbo.account29 (
  id INT PRIMARY KEY, external_id INT,
  CONSTRAINT external29 UNIQUE(external_id))
CREATE TABLE dbo.bill29 (
  id INT PRIMARY KEY,
  acct INT NOT NULL, units INT NOT NULL CONSTRAINT assign29 DEFAULT 1, price INT NOT NULL,
  extended AS units * price PERSISTED, amount DECIMAL(38,8),
  posted DATETIME2(7), label NVARCHAR(40), payload VARBINARY(8),
  CONSTRAINT owner29 FOREIGN KEY(acct) REFERENCES dbo.account29(id))
ALTER TABLE dbo.bill29 WITH NOCHECK ADD CONSTRAINT valid29 CHECK(units>0)
CREATE INDEX price30 ON dbo.bill29(price)
CREATE INDEX sort29 ON dbo.bill29(acct,id)
CREATE TABLE dbo.heap29(n INT, memo NVARCHAR(16))
CREATE TABLE dbo.empty29(id BIGINT PRIMARY KEY)
INSERT dbo.account29 VALUES (7,NULL),(8,8)
INSERT dbo.bill29(id,acct,units,price,amount,posted,label,payload)
VALUES (701,7,1+{{seed}}*48271%9,11,-123456789012345678901234567890.12345678,'2024-02-29T23:59:59.123456',N'中文🧪é  ',0x00FF0100)
INSERT dbo.bill29(id,acct,units,price,amount,posted,label,payload)
VALUES (702,7,3,19,0.00000001,'2000-01-01T00:00:00',N'',0x)
INSERT dbo.bill29(id,acct,units,price) VALUES(703,8,2,7)
INSERT dbo.heap29 VALUES (4,N'NEVER_LOG'),(NULL,NULL),(4,N'NEVER_LOG'),(NULL,NULL),(0,N'')
GO
CREATE VIEW dbo.lines29 AS
 SELECT b.id,a.id AS acct,b.extended
 FROM dbo.bill29 b JOIN dbo.account29 a ON b.acct=a.id
GO
CREATE VIEW dbo.recent30 AS
 SELECT id,acct,extended FROM dbo.lines29 WHERE acct=7
GO
CREATE VIEW dbo.echo29 AS SELECT n,memo FROM dbo.heap29
GO
