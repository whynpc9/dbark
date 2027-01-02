CREATE OR REPLACE PROCEDURE public.p_place_order(IN cid integer, IN sku integer, IN qty integer, INOUT order_id integer DEFAULT NULL::integer)
 LANGUAGE plpgsql
AS $procedure$
DECLARE
    c public.customers%ROWTYPE;
    price public.orders.amount%TYPE := 9.99;
    msg text;
BEGIN
    SELECT * INTO STRICT c FROM public.customers WHERE id = cid;
    BEGIN
        UPDATE public.stock AS s SET qty = s.qty - p_place_order.qty WHERE s.sku = p_place_order.sku;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'unknown sku %', sku USING ERRCODE = 'P0100';
        END IF;
        INSERT INTO public.orders (cid, qty, amount, status)
        VALUES (c.id, qty, qty * price * (1 - public.fn_discount(qty * price, c.tier)), 'open')
        RETURNING id INTO order_id;
    EXCEPTION
        WHEN check_violation OR not_null_violation THEN
            GET STACKED DIAGNOSTICS msg = MESSAGE_TEXT;
            INSERT INTO public.audit_log (entity, op, note) VALUES ('orders', 'E', msg);
        WHEN SQLSTATE 'P0100' THEN
            order_id := -1;
    END;
    CALL public.p_audit('orders', order_id);
    COMMIT;
EXCEPTION
    WHEN no_data_found THEN
        RAISE NOTICE 'no customer';
    WHEN OTHERS THEN
        RAISE;
END;
$procedure$
