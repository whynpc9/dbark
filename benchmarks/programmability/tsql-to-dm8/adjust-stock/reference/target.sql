CREATE PROCEDURE "p_adjust_stock"(RACK INT, DELTA INT, AFFECTED IN OUT INT) AS
BEGIN
    UPDATE "StockBins" SET "qty" = "qty" + DELTA WHERE "rack_id" = RACK AND "locked" = 0;
    AFFECTED := SQL%ROWCOUNT;
    SELECT "id" AS BIN_ID, "qty" AS ON_HAND FROM "StockBins" WHERE "rack_id" = RACK ORDER BY "id";
EXCEPTION
    WHEN OTHERS THEN
        ROLLBACK;
        RAISE;
END;
