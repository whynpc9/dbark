CREATE OR REPLACE FUNCTION public.fn_handlers(a integer, b integer)
 RETURNS integer
 LANGUAGE plpgsql
AS $function$
DECLARE res integer;
BEGIN
    BEGIN
        res := a / b;
    EXCEPTION WHEN division_by_zero THEN
        res := 0;
    END;
    BEGIN
        res := res + a / b;
    EXCEPTION WHEN division_by_zero THEN
        BEGIN
            RAISE WARNING 'again';
        END;
    END;
    IF res = 0 THEN RETURN 0; END IF;
    IF res = 0 THEN RETURN 0; END IF;
    ASSERT res > 0, 'positive';
    RETURN res;
END;
$function$
