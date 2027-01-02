CREATE FUNCTION f(a integer) RETURNS integer LANGUAGE plpgsql AS $function$
BEGIN
    IF a = 1 RETURN check_one(a); END IF;
    DELETE FROM orders;
    RETURN a;
END;
$function$
