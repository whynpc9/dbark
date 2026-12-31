CREATE TABLE public.customers (id integer PRIMARY KEY, name text);
CREATE TABLE public.orders (
    id integer PRIMARY KEY, cid integer, qty integer NOT NULL DEFAULT 1,
    amount numeric(19,4) NOT NULL, discount numeric(19,4),
    sign_test integer GENERATED ALWAYS AS (-qty * id) STORED,
    total numeric GENERATED ALWAYS AS (qty * amount) STORED,
    CONSTRAINT ck_amount CHECK (amount >= 0 AND (discount IS NULL OR discount <= amount))
);
CREATE FUNCTION public.fn_amount(numeric) RETURNS numeric LANGUAGE sql IMMUTABLE AS 'SELECT $1';
CREATE VIEW public.v_totals AS
SELECT c.id, SUM(o.amount) AS total, COUNT(*) AS n
FROM public.customers AS c LEFT JOIN public.orders AS o ON o.cid = c.id
WHERE c.name IS NOT NULL GROUP BY c.id;
CREATE VIEW public.v_detail AS
SELECT o.id, CASE WHEN o.qty > 1 THEN c.name || '!' ELSE '-' END AS label,
       CAST(o.amount AS numeric(20,4)) AS amount
FROM public.orders o INNER JOIN public.customers c ON o.cid = c.id;
CREATE VIEW public.v_rank AS
SELECT id, ROW_NUMBER() OVER (ORDER BY id) AS pos FROM public.orders;
CREATE VIEW public.v_udf AS
SELECT public.fn_amount(amount) AS x FROM public.orders;
CREATE VIEW public.v_cte AS
WITH chosen AS (SELECT id FROM public.orders) SELECT id FROM chosen;
CREATE VIEW public.v_conditional AS
SELECT CASE WHEN SUM(qty) > 0 THEN SUM(qty) ELSE 0 END AS total,
       (SUM(qty) > 0)::int AS has_qty
FROM public.orders;
