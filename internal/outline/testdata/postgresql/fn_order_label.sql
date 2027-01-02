CREATE OR REPLACE FUNCTION public.fn_order_label(oid integer)
 RETURNS text
 LANGUAGE sql
 STABLE
AS $function$
SELECT CASE WHEN o.amount > 1000 THEN 'big' WHEN o.amount > 100 THEN 'medium' ELSE coalesce(o.status, '-') END || ' ' || c.name
FROM orders o JOIN customers c ON c.id = o.cid WHERE o.id = oid;
$function$
