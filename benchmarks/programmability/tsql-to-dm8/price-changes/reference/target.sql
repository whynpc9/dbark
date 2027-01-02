CREATE TRIGGER "tr_reprice" AFTER UPDATE ON "PriceList" FOR EACH ROW
BEGIN
    IF :NEW."cents" <> :OLD."cents" OR (:NEW."cents" IS NULL AND :OLD."cents" IS NOT NULL)
        OR (:NEW."cents" IS NOT NULL AND :OLD."cents" IS NULL) THEN
        INSERT INTO "PriceChanges" ("sku", "before_cents", "after_cents")
        VALUES (:NEW."sku", :OLD."cents", :NEW."cents");
    END IF;
END;
