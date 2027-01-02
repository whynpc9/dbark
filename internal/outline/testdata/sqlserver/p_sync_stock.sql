CREATE PROCEDURE dbo.p_sync_stock @feed xml
AS
WITH src AS (
    SELECT n.r.value('@sku', 'int') AS sku, n.r.value('@qty', 'int') AS qty FROM @feed.nodes('/stock/row') AS n(r)
)
MERGE INTO dbo.stock WITH (HOLDLOCK) AS t
USING src AS s ON t.sku = s.sku
WHEN MATCHED AND s.qty = 0 THEN DELETE
WHEN MATCHED THEN UPDATE SET qty = CASE WHEN s.qty > 9999 THEN 9999 ELSE s.qty END
WHEN NOT MATCHED BY TARGET AND s.qty > 0 THEN INSERT (sku, qty) VALUES (s.sku, s.qty)
OUTPUT 'stock', COALESCE(inserted.sku, deleted.sku), LEFT($action, 1) INTO dbo.audit_log (entity, entity_id, op);
