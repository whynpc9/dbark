CREATE TABLE dbo.customers (id int PRIMARY KEY, name nvarchar(64));
CREATE TABLE dbo.orders (
    id int PRIMARY KEY, cid int, qty int NOT NULL CONSTRAINT df_qty DEFAULT ((1)),
    amount decimal(19,4) NOT NULL, discount decimal(19,4),
    sign_test AS (-qty * id),
    total AS ([qty] * [amount]),
    CONSTRAINT ck_amount CHECK (amount >= 0 AND (discount IS NULL OR discount <= amount))
);
GO
CREATE FUNCTION dbo.fn_amount(@n decimal(19,4)) RETURNS decimal(19,4)
AS BEGIN RETURN @n; END;
GO
CREATE VIEW dbo.v_totals AS
SELECT c.id, SUM(o.amount) AS total, COUNT(*) AS n
FROM dbo.customers AS c LEFT JOIN dbo.orders AS o ON o.cid = c.id
WHERE c.name IS NOT NULL GROUP BY c.id;
GO
CREATE VIEW [dbo].[v_detail] AS
SELECT o.id, CASE WHEN o.qty > 1 THEN c.name + N'!' ELSE N'-' END AS label,
       CAST(o.amount AS decimal(20,4)) AS amount
FROM dbo.orders o INNER JOIN dbo.customers c ON o.cid = c.id;
GO
CREATE VIEW dbo.v_rank AS
SELECT id, ROW_NUMBER() OVER (ORDER BY id) AS pos FROM dbo.orders;
GO
CREATE VIEW dbo.v_udf AS
SELECT dbo.fn_amount(amount) AS x FROM dbo.orders;
GO
CREATE VIEW dbo.v_cte AS
WITH chosen AS (SELECT id FROM dbo.orders) SELECT id FROM chosen;
GO
CREATE VIEW dbo.v_conditional AS
SELECT CASE WHEN SUM(qty) > 0 THEN SUM(qty) ELSE 0 END AS total
FROM dbo.orders;
