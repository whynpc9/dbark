CREATE OR REPLACE PROCEDURE public.p_sync_stock(IN feed jsonb)
 LANGUAGE plpgsql
AS $procedure$
BEGIN
    MERGE INTO public.stock AS t
    USING (SELECT (e->>'sku')::int AS sku, (e->>'qty')::int AS qty FROM jsonb_array_elements(feed) AS e) AS s ON t.sku = s.sku
    WHEN MATCHED AND s.qty = 0 THEN DELETE
    WHEN MATCHED THEN UPDATE SET qty = s.qty
    WHEN NOT MATCHED THEN INSERT (sku, qty) VALUES (s.sku, s.qty);
    INSERT INTO public.customers AS c (id, name)
    SELECT x.id, x.name FROM jsonb_to_recordset(feed) AS x(id integer, name text)
    ON CONFLICT (id) DO UPDATE SET name = CASE WHEN excluded.name = '' THEN c.name ELSE excluded.name END;
    INSERT INTO public.stock VALUES (1, 0) ON CONFLICT DO NOTHING;
END;
$procedure$
