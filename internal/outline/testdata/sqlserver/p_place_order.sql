CREATE PROCEDURE dbo.p_place_order
    @cid int,
    @sku int,
    @qty int = 1,
    @order_id int = NULL OUTPUT
WITH EXECUTE AS OWNER
AS
BEGIN
    SET NOCOUNT, XACT_ABORT ON;
    DECLARE @new TABLE (id int, amount decimal(19,4));
    IF @qty <= 0
    BEGIN
        RAISERROR (N'qty must be positive', 16, 1) WITH NOWAIT;
        RETURN 1;
    END
    BEGIN TRY
        BEGIN TRANSACTION;
        UPDATE dbo.stock WITH (UPDLOCK) SET qty = qty - @qty WHERE sku = @sku AND qty >= @qty;
        IF @@ROWCOUNT = 0
            THROW 50001, N'not enough stock', 1;
        INSERT INTO dbo.orders (cid, qty, amount, status)
        OUTPUT inserted.id, inserted.amount INTO @new (id, amount)
        SELECT @cid, @qty, @qty * 9.99 * (1 - ISNULL(dbo.fn_discount(@qty * 9.99, c.tier), 0)), 'open'
        FROM dbo.customers c WHERE c.id = @cid;
        SELECT @order_id = id FROM @new;
        EXEC dbo.p_audit @entity = 'orders', @id = @order_id;
        COMMIT TRANSACTION;
    END TRY
    BEGIN CATCH
        IF XACT_STATE() <> 0
            ROLLBACK TRANSACTION;
        INSERT INTO dbo.audit_log (entity, op, note) VALUES ('orders', 'E', ERROR_MESSAGE());
        THROW;
    END CATCH;
    RETURN 0;
END
