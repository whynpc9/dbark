CREATE PROCEDURE dbo.p_adjust_stock @rack int, @delta int, @affected int OUTPUT AS
BEGIN
    UPDATE dbo.StockBins SET qty = qty + @delta WHERE rack_id = @rack AND locked = 0;
    SET @affected = @@ROWCOUNT;
    SELECT id AS BIN_ID, qty AS ON_HAND FROM dbo.StockBins WHERE rack_id = @rack ORDER BY id;
END
