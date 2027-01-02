CREATE PROCEDURE dbo.[p_keywords; END] @a int, @b int
AS
/* IF 1 = 1 BEGIN /* nested END */ EXEC ('x') */
BEGIN
    DECLARE @s varchar(200) = 'BEGIN IF x THEN ''END'' ELSE EXEC(@sql)'; -- END ELSE
    SELECT 1 AS [begin], 2 AS "end", 3 AS [if], [else] = 4, t.[select] FROM (SELECT 5 AS [select]) AS t;
    IF @a > = @b AND @a < > 3 SELECT @s AS [WHILE 1 = 1]
    ELSE IF CASE WHEN @a = 1 THEN CASE @b WHEN 1 THEN 1 ELSE 2 END ELSE 3 END = 2 SELECT 'case' AS result
    IF (SELECT COUNT(*) FROM sys.objects WHERE [name] = 'END') > 0 BEGIN SELECT 1 x; END ELSE BEGIN SELECT 2 x END
    WHILE (@a < 3) SET @a = @a + 1
    SELECT id FROM dbo.orders ORDER BY id OFFSET 0 ROWS FETCH NEXT 5 ROWS ONLY
    ALTER TABLE dbo.orders WITH NOCHECK ADD CONSTRAINT fk_x FOREIGN KEY (cid) REFERENCES dbo.customers (id) ON DELETE SET NULL ON UPDATE CASCADE
    ALTER TABLE dbo.orders DROP CONSTRAINT fk_x
    DROP TABLE IF EXISTS #a, #b
    IF @a = 3 BEGIN TRAN ELSE SAVE TRAN s1
    IF @@TRANCOUNT > 0 COMMIT
END
