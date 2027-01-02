CREATE PROCEDURE dbo.p_due_items @owner_id int, @cutoff int AS
BEGIN
    SELECT id AS ITEM_ID, cents AS DUE_CENTS
    FROM dbo.Instalments
    WHERE customer_id = @owner_id AND due_day <= @cutoff AND paid = 0
    ORDER BY due_day, id;
END
