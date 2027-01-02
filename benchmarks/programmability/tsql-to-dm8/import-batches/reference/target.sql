CREATE TRIGGER "tr_batch" AFTER INSERT ON "ManifestItems" FOR EACH STATEMENT
BEGIN
    UPDATE "ImportStats" SET "batches" = "batches" + 1 WHERE "id" = 1;
END;
