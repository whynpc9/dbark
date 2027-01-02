CREATE OR REPLACE FUNCTION public.fn_discount(amount numeric, tier text DEFAULT lower('A'::text))
 RETURNS numeric
 LANGUAGE plpgsql
 IMMUTABLE
AS $function$
DECLARE
    rate numeric(9,4) := 0;
BEGIN
    IF amount IS NULL THEN
        RETURN NULL;
    END IF;
    IF amount >= 10000 THEN
        rate := 0.10;
    ELSIF amount >= 1000 THEN
        rate := 0.05;
    ELSE
        rate := 0.01;
    END IF;
    CASE tier
        WHEN 'A', 'S' THEN rate := rate + 0.02;
        WHEN 'B' THEN rate := rate + 0.01;
    END CASE;
    RETURN rate;
END;
$function$
