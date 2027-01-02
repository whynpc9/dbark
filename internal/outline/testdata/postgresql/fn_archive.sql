CREATE OR REPLACE FUNCTION public.fn_archive(before timestamp without time zone)
 RETURNS integer
 LANGUAGE plpgsql
AS $function$
DECLARE n integer;
BEGIN
    CREATE TEMP TABLE IF NOT EXISTS work (id integer, total numeric(19,4)) ON COMMIT DROP;
    TRUNCATE work, public.audit_log;
    WITH moved AS (
        DELETE FROM public.orders o USING public.customers c WHERE o.cid = c.id AND o.placed < before RETURNING o.*
    ), orders AS (
        SELECT id FROM orders WHERE placed IS NULL
    )
    INSERT INTO work (id, total) SELECT m.id, m.amount FROM moved m WHERE NOT EXISTS (SELECT FROM orders x WHERE x.id = m.id);
    GET DIAGNOSTICS n = ROW_COUNT;
    CREATE TABLE archive_copy AS SELECT w.id, extract(epoch FROM before) AS e FROM work w;
    LOCK TABLE public.orders IN SHARE MODE;
    PERFORM set_config('app.archived', n::text, true), pg_sleep(0);
    RETURN n;
END;
$function$
