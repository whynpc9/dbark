CREATE PROCEDURE dbo.p_add_credit @delta int, @balance int OUTPUT AS
BEGIN
    SET @balance = ISNULL(@balance, 0) + @delta;
END
