CREATE FUNCTION dbo.fn_open_balance(@customer_id int, @through_day int) RETURNS bigint AS
BEGIN
    IF @customer_id IS NULL RETURN NULL;
    DECLARE @balance bigint;
    SELECT @balance = SUM(r.cents)
    FROM dbo.Receivables AS r
    WHERE r.customer_id = @customer_id AND r.due_day <= @through_day AND r.reversed = 0;
    RETURN ISNULL(@balance, 0);
END
