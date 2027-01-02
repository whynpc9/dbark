CREATE OR REPLACE FUNCTION public.trg_ddl()
 RETURNS event_trigger
 LANGUAGE plpgsql
AS $function$
DECLARE obj record;
BEGIN
    FOR obj IN SELECT * FROM pg_event_trigger_ddl_commands() WITH ORDINALITY AS d LOOP
        RAISE NOTICE '%', obj.object_identity;
    END LOOP;
END;
$function$
