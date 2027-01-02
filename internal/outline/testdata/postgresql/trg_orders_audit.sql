CREATE OR REPLACE FUNCTION public.trg_orders_audit()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
BEGIN
    IF TG_OP = 'DELETE' THEN
        INSERT INTO audit_log (entity, entity_id, op) VALUES (TG_TABLE_NAME, OLD.id, 'D');
        RETURN OLD;
    ELSIF TG_OP = 'UPDATE' THEN
        IF NEW.status IS DISTINCT FROM OLD.status THEN
            INSERT INTO audit_log (entity, entity_id, op, note)
            VALUES (TG_TABLE_NAME, NEW.id, 'U', OLD.status || ' -> ' || NEW.status);
        END IF;
    ELSE
        NEW.placed = COALESCE(NEW.placed, now());
    END IF;
    RETURN NEW;
END $function$
