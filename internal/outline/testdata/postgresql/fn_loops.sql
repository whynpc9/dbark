CREATE OR REPLACE FUNCTION public.fn_loops(n integer, ids integer[])
 RETURNS TABLE(k integer, v text)
 LANGUAGE plpgsql
AS $function$
<<main>>
DECLARE i integer := 0; r record; x integer;
BEGIN
    FOR i IN REVERSE n..1 BY 2 LOOP
        CONTINUE WHEN i % 3 = 0;
        k := i; v := repeat('x', i); RETURN NEXT;
    END LOOP;
    <<rows>>
    FOR r IN SELECT o.id, o.status FROM public.orders o WHERE o.qty > n LOOP
        FOREACH x IN ARRAY ids LOOP
            EXIT rows WHEN x = r.id;
            IF x < 0 THEN CONTINUE rows; END IF;
        END LOOP;
    END LOOP rows;
    WHILE i < 10 LOOP i := i + 1; END LOOP;
    LOOP
        i := i - 1;
        EXIT WHEN i <= 0;
        IF i = 5 THEN EXIT main; END IF;
    END LOOP;
    FOR k, v IN (SELECT id, name FROM public.customers) LOOP RETURN NEXT; END LOOP;
END main
$function$
