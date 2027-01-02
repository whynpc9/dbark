CREATE TRIGGER dbo.tr_reprice ON dbo.PriceList AFTER UPDATE AS
BEGIN
    INSERT INTO dbo.PriceChanges (sku, before_cents, after_cents)
    SELECT i.sku, d.cents, i.cents FROM inserted AS i JOIN deleted AS d ON d.sku = i.sku
    WHERE i.cents <> d.cents OR (i.cents IS NULL AND d.cents IS NOT NULL)
        OR (i.cents IS NOT NULL AND d.cents IS NULL);
END
