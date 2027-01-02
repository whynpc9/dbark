CREATE OR REPLACE FUNCTION public.fn_cursors(lim integer)
 RETURNS refcursor
 LANGUAGE plpgsql
AS $function$
DECLARE
    bound CURSOR (low integer) FOR SELECT id, amount FROM public.orders WHERE amount > low;
    res refcursor := 'res';
    rec record;
BEGIN
    FOR o IN bound(lim) LOOP
        UPDATE public.orders SET qty = 1 WHERE CURRENT OF bound;
    END LOOP;
    OPEN bound(low := lim);
    LOOP
        FETCH NEXT FROM bound INTO rec;
        EXIT WHEN NOT FOUND;
    END LOOP;
    MOVE FIRST FROM bound;
    CLOSE bound;
    OPEN res NO SCROLL FOR SELECT c.name FROM public.customers c ORDER BY 1;
    RETURN res;
END;
$function$
