CREATE FUNCTION dbo.fn_restock(@remaining int) RETURNS int AS
BEGIN
    IF @remaining IS NULL RETURN NULL;
    IF @remaining <= 0 RETURN 2;
    IF @remaining < 12 RETURN 1;
    RETURN 0;
END
