CREATE OR REPLACE FUNCTION public.fn_balance(c integer)
 RETURNS numeric
 LANGUAGE sql
BEGIN ATOMIC
 INSERT INTO audit_log (entity, entity_id) VALUES ('balance'::text, fn_balance.c);
 SELECT (cu.credit - COALESCE(sum(o.amount), (0)::numeric))
    FROM (customers cu LEFT JOIN orders o ON ((o.cid = cu.id)))
   WHERE (cu.id = fn_balance.c)
   GROUP BY cu.credit;
END
