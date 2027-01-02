CREATE FUNCTION dbo.fn_customer_orders (@cid int)
RETURNS TABLE WITH SCHEMABINDING
AS
RETURN (
    WITH recent (id, amount, n) AS (
        SELECT o.id, o.amount, ROW_NUMBER() OVER (PARTITION BY o.cid ORDER BY o.placed DESC)
        FROM dbo.orders AS o WHERE o.cid = @cid
    )
    SELECT r.id, r.amount, CASE WHEN r.n = 1 THEN 'last' ELSE 'older' END AS age
    FROM recent r LEFT JOIN dbo.customers c ON c.id = @cid
);
