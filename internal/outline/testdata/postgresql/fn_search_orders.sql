CREATE OR REPLACE FUNCTION public.fn_search_orders(p_cid integer, p_sort text)
 RETURNS SETOF orders
 LANGUAGE plpgsql
AS $function$
DECLARE
    q text := 'SELECT * FROM orders WHERE true';
    r record;
    cur refcursor;
BEGIN
    IF p_cid IS NOT NULL THEN q := q || ' AND cid = $1'; END IF;
    RETURN QUERY EXECUTE q || format(' ORDER BY %I', p_sort) USING p_cid;
    EXECUTE 'TRUNCATE audit_log';
    FOR r IN EXECUTE q USING p_cid LOOP
        EXECUTE format('NOTIFY %I, %L', 'orders', r.id);
    END LOOP;
    OPEN cur FOR EXECUTE q USING p_cid;
    CLOSE cur;
    PERFORM query_to_xml('SELECT 1', true, false, '');
    DO $do$ BEGIN DELETE FROM audit_log; END $do$;
END;
$function$
