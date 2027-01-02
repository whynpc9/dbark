CREATE TRIGGER dbo.tr_open_orders ON dbo.v_open_orders WITH EXECUTE AS CALLER INSTEAD OF INSERT
NOT FOR REPLICATION AS
IF NOT EXISTS (SELECT * FROM inserted WHERE amount < 0)
    INSERT dbo.orders (cid, amount, status) SELECT cid, amount, 'open' FROM inserted
ELSE
    THROW 50002, 'negative amount', 1
