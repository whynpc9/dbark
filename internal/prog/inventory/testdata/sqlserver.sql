SET QUOTED_IDENTIFIER ON
GO
CREATE SCHEMA sales
GO
CREATE USER reader35 FOR LOGIN reader35
GRANT VIEW DEFINITION TO reader35
GRANT SELECT ON SCHEMA::dbo TO reader35
GRANT SELECT ON SCHEMA::sales TO reader35
GO
CREATE TYPE dbo.Code FROM varchar(12) NOT NULL
GO
CREATE TABLE dbo.Orders (id int NOT NULL PRIMARY KEY, amount money NOT NULL, rate decimal(5,4) NOT NULL)
CREATE TABLE dbo.OrderLog (id int NOT NULL PRIMARY KEY, note varchar(40))
GO
CREATE FUNCTION dbo.fn_net(@amount money, @rate decimal(5,4) = 0.1) RETURNS money WITH SCHEMABINDING
AS BEGIN /* keep SECRET_LITERAL */ RETURN @amount * (1 - @rate) END
GO
CREATE FUNCTION dbo.fn_total(@id int) RETURNS money AS
BEGIN
  DECLARE @v money
  SELECT @v = dbo.fn_net(amount, rate) FROM orders WHERE id = @id
  RETURN ISNULL(@v, 0)
END
GO
CREATE FUNCTION dbo.fn_rows(@min money) RETURNS TABLE AS RETURN (SELECT id, amount FROM dbo.Orders WHERE amount >= @min)
GO
CREATE FUNCTION dbo.fn_list(@code dbo.Code) RETURNS @r TABLE (n int NOT NULL, c varchar(12)) AS
BEGIN
  DECLARE @i int = 0
  WHILE @i < 3 BEGIN INSERT INTO @r VALUES (@i, @code); SET @i += 1 END
  RETURN
END
GO
SET QUOTED_IDENTIFIER OFF
GO
CREATE PROCEDURE dbo.p_dynamic @name sysname, @n int OUTPUT WITH EXECUTE AS OWNER AS
BEGIN SET NOCOUNT ON; EXEC ("SELECT COUNT(*) FROM dbo.Orders WHERE 'SECRET_LITERAL' = ''") END
GO
SET QUOTED_IDENTIFIER ON
GO
CREATE PROCEDURE dbo.p_many AS
BEGIN TRANSACTION
SELECT id FROM dbo.Orders
SELECT amount FROM dbo.Orders
COMMIT
GO
CREATE PROCEDURE dbo.p_secret WITH ENCRYPTION AS SELECT id FROM dbo.Orders
GO
CREATE SYNONYM dbo.syn_other FOR other35.dbo.t
GO
CREATE PROCEDURE dbo.p_remote AS
EXEC xp_msver
SELECT a.id FROM dbo.syn_other a JOIN other35.dbo.t b ON b.id = a.id JOIN #caller c ON c.id = a.id
GO
CREATE PROCEDURE dbo.p_numbered AS SELECT 1
GO
CREATE PROCEDURE dbo.p_numbered;2 AS SELECT 2
GO
CREATE FUNCTION sales.fn_absent(@a int) RETURNS int AS BEGIN RETURN (SELECT COUNT(*) FROM sales.nowhere WHERE id = @a) END
GO
CREATE TRIGGER dbo.tr_order ON dbo.Orders AFTER INSERT, UPDATE AS
INSERT INTO dbo.OrderLog (id, note) SELECT id, 'SECRET_LITERAL' FROM inserted
GO
EXEC sp_settriggerorder @triggername = 'dbo.tr_order', @order = 'First', @stmttype = 'INSERT'
GO
CREATE TRIGGER dbo.tr_instead ON dbo.OrderLog INSTEAD OF DELETE AS DELETE FROM dbo.OrderLog WHERE id IN (SELECT id FROM deleted)
GO
DISABLE TRIGGER dbo.tr_instead ON dbo.OrderLog
GO
CREATE TRIGGER tr_ddl ON DATABASE FOR DROP_TABLE AS PRINT 'no'
GO
