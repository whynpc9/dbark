CREATE PROCEDURE "p_due_items"(OWNER_ID INT, CUTOFF INT) AS
BEGIN
    SELECT "id" AS ITEM_ID, "cents" AS DUE_CENTS FROM "Instalments"
    WHERE "customer_id" = OWNER_ID AND "due_day" <= CUTOFF AND "paid" = 0
    ORDER BY "due_day", "id" DESC;
END;
