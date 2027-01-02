CREATE PROCEDURE dbo.p_retry @id int
AS
BEGIN
    DECLARE @try int = 0;
    WHILE @try < 3
    BEGIN
        BEGIN TRY
            UPDATE dbo.orders SET status = 'sent' WHERE id = @id;
            IF @@ROWCOUNT = 0 RETURN 1;
            UPDATE dbo.orders SET qty = qty + 0 WHERE id = @id;
            IF @@ROWCOUNT = 0 RETURN 2;
            RETURN 0;
        END TRY
        BEGIN CATCH
            SET @try = @try + 1;
            BEGIN TRY
                INSERT INTO dbo.audit_log (entity, entity_id, note) VALUES ('orders', @id, ERROR_MESSAGE());
            END TRY
            BEGIN CATCH
                PRINT ERROR_MESSAGE();
            END CATCH
            IF ERROR_NUMBER() <> 1205 THROW;
            WAITFOR DELAY '00:00:01';
        END CATCH
    END
    IF @try = 3 RETURN 3;
    IF @try = 3 RETURN 3;
END
