CREATE PROC dbo.p_close_period @until datetime2
AS
DECLARE @id int, @amount decimal(19,4), @status varchar(10), @skipped int = 0;
DECLARE c CURSOR LOCAL FAST_FORWARD FOR
    SELECT id, amount, status FROM dbo.orders WHERE placed < @until ORDER BY id
    FOR READ ONLY;
OPEN c;
FETCH NEXT FROM c INTO @id, @amount, @status;
WHILE @@FETCH_STATUS = 0
BEGIN
    IF @status = 'void'
    BEGIN
        SET @skipped += 1;
        FETCH NEXT FROM c INTO @id, @amount, @status;
        CONTINUE;
    END;
    IF @amount IS NULL BREAK;
    UPDATE dbo.orders SET status = CASE WHEN @amount = 0 THEN 'free' WHEN @amount < 0 THEN 'credit' ELSE 'closed' END
    WHERE CURRENT OF c;
    FETCH NEXT FROM c INTO @id, @amount, @status;
END;
CLOSE c;
DEALLOCATE c;
SELECT id, status FROM dbo.orders WHERE placed < @until;
SELECT @skipped AS skipped;
