CREATE PROCEDURE dbo.p_missing_end @a int AS
BEGIN
    IF @a = 1
    BEGIN
        DELETE FROM dbo.orders WHERE id = @a;
    SELECT 1 AS done;
END
