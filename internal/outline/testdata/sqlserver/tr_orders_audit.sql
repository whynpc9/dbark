CREATE TRIGGER dbo.tr_orders_audit ON dbo.orders
AFTER INSERT, UPDATE, DELETE
AS
BEGIN
    IF @@ROWCOUNT = 0 RETURN;
    SET NOCOUNT ON;
    IF TRIGGER_NESTLEVEL() > 1 RETURN;
    IF EXISTS (SELECT 1 FROM inserted) AND EXISTS (SELECT 1 FROM deleted)
    BEGIN
        IF UPDATE(status) OR UPDATE (amount)
            INSERT INTO dbo.audit_log (entity, entity_id, op, note)
            SELECT 'orders', i.id, 'U', CONCAT(d.status, N' -> ', i.status)
            FROM inserted i JOIN deleted d ON d.id = i.id
            WHERE ISNULL(d.status, '') <> ISNULL(i.status, '')
    END
    ELSE
        INSERT INTO dbo.audit_log (entity, entity_id, op)
        SELECT 'orders', COALESCE(i.id, d.id), CASE WHEN d.id IS NULL THEN 'I' ELSE 'D' END
        FROM inserted i FULL JOIN deleted d ON d.id = i.id;
END
