CREATE PROCEDURE dbo.p_search_orders @cid int = NULL, @status varchar(10) = NULL, @sort sysname = N'id'
AS
BEGIN
    DECLARE @sql nvarchar(max) = N'SELECT id, amount FROM dbo.orders WHERE 1 = 1';
    IF @cid IS NOT NULL SET @sql += N' AND cid = @cid';
    IF @status IS NOT NULL SET @sql += N' AND status = @status';
    SET @sql += N' ORDER BY ' + QUOTENAME(@sort);
    EXEC sys.sp_executesql @sql, N'@cid int, @status varchar(10)', @cid = @cid, @status = @status;
    EXEC ('SELECT COUNT(*) FROM dbo.orders');
    EXECUTE ('DELETE FROM dbo.audit_log WHERE entity = ''' + @sort + '''');
    INSERT INTO dbo.audit_log (note) EXEC (@sql);
END
