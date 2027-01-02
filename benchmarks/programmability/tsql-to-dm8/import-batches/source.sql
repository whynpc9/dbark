CREATE TRIGGER dbo.tr_batch ON dbo.ManifestItems AFTER INSERT AS
BEGIN
    UPDATE dbo.ImportStats SET batches = batches + 1 WHERE id = 1;
END
