CREATE FUNCTION f(a integer) RETURNS integer LANGUAGE plpython3u AS $function$ return a if a else 0 $function$
