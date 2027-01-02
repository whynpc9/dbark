CREATE PROCEDURE dbo.p_dispatch @handler sysname, @arg int
AS
BEGIN
    DECLARE @rc int;
    EXEC @rc = @handler @arg;
    IF @rc <> 0 EXEC @rc = archive.dbo.p_report @code = @rc OUTPUT;
    EXEC dbo.p_numbered;2 @arg;
    EXEC [remote_srv].[erp].[dbo].[p_notify] @arg;
    EXEC ('UPDATE dbo.queue SET done = 1') AT remote_srv;
    EXEC master..xp_cmdshell 'dir';
    SELECT q.id FROM OPENQUERY(remote_srv, 'SELECT id FROM dbo.queue') AS q
    JOIN archive.dbo.orders AS a ON a.id = q.id CROSS APPLY archive.dbo.fn_split(a.status) AS s;
END;
