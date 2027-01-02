CREATE FUNCTION dbo.fn_carton_fee(@pieces int, @capacity int = 12) RETURNS bigint AS
BEGIN
    RETURN CAST(@pieces AS bigint) / @capacity * 75;
END
