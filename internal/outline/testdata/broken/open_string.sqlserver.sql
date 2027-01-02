CREATE PROCEDURE dbo.p_open_string @a int AS
IF @a = 1 DELETE FROM dbo.orders;
PRINT 'never closed;
DROP TABLE dbo.orders;
