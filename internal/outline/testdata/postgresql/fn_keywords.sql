CREATE OR REPLACE FUNCTION public."fn_keywords; END"(a integer, "if" integer)
 RETURNS text
 LANGUAGE plpgsql
AS $function$
#variable_conflict use_variable
DECLARE
    open integer := 1; "begin" text = E'it\'s; END IF;'; s text := $q$ IF x THEN EXECUTE 'y'; END IF; $q$;
BEGIN
    /* IF true THEN /* nested */ EXECUTE 'x'; */
    open := open + 1; -- END LOOP;
    "begin" := U&'\0041' || s || B'01'::text;
    if "if"=-1 and a<>2 then return 'A'; elseif (CASE WHEN a = 1 THEN CASE "if" WHEN 1 THEN 1 ELSE 2 END ELSE 3 END) = 2 then return 'B'; end if;
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_class WHERE relname = 'END') THEN NULL; END/* gap */IF;
    RETURN count(*)::text FROM public.orders;
END;
$function$
