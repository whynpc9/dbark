CREATE FUNCTION f(a integer) RETURNS integer LANGUAGE plpgsql AS $function$
BEGIN
    FOR i IN 1..a LOOP
        IF i = 2 THEN DELETE FROM orders WHERE id = i;
    END LOOP;
    PERFORM notify_all(a);
    RETURN a;
END;
$function$
