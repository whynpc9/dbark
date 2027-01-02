CREATE PROCEDURE dbo.p_unknown @a int AS
BEGIN
    IF @a = 1 UPDATE dbo.orders SET qty = 1;
    FROBNICATE dbo.orders USING dbo.fn_hidden(@a);
    IF @a = 2 EXEC (@a);
END
