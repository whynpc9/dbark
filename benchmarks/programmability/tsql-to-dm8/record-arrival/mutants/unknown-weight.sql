CREATE TRIGGER "tr_arrival" AFTER INSERT ON "Arrivals" FOR EACH ROW
BEGIN
    INSERT INTO "ArrivalLog" ("source_id", "weight") VALUES (:NEW."id", COALESCE(:NEW."weight", 0));
END;
