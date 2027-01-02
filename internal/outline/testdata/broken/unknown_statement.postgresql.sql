CREATE FUNCTION f(a integer) RETURNS integer LANGUAGE plpgsql AS $function$
BEGIN
    IF a = 1 THEN RETURN 1; END IF;
    frobnicate orders USING hidden_call(a);
    IF a = 2 THEN EXECUTE 'x' || a; END IF;
    RETURN a;
END;
$function$
