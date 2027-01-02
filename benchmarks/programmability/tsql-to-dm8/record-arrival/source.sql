CREATE TRIGGER dbo.tr_arrival ON dbo.Arrivals AFTER INSERT AS
BEGIN
    INSERT INTO dbo.ArrivalLog (source_id, weight)
    SELECT id, weight FROM inserted;
END
