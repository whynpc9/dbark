CREATE TRIGGER tr_ddl_guard ON DATABASE FOR DROP_TABLE, ALTER_TABLE
AS
DECLARE @e xml = EVENTDATA();
IF @e.value('(/EVENT_INSTANCE/ObjectName)[1]', 'sysname') LIKE N'keep[_]%'
BEGIN
    PRINT 'protected';
    ROLLBACK;
END
