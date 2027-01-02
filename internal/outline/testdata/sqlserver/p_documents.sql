CREATE PROCEDURE dbo.p_documents @doc nvarchar(max), @node hierarchyid
AS
BEGIN
    DECLARE @x xml = (SELECT id AS '@id', name FROM dbo.customers FOR XML PATH('customer'), ROOT('customers'), TYPE);
    SET @x.modify('delete /customers/customer[1]');
    INSERT INTO dbo.orders (cid, qty)
    SELECT j.cid, j.qty FROM OPENJSON(@doc, '$.orders') WITH (cid int '$.cid', qty int '$.qty') AS j
    WHERE ISJSON(@doc) = 1;
    SELECT c.r.value('(name)[1]', 'nvarchar(64)') AS name, STUFF((SELECT ',' + LTRIM(o.id) FROM dbo.orders o WHERE o.cid = c.r.value('@id', 'int') FOR XML PATH('')), 1, 1, '') AS ids
    FROM @x.nodes('/customers/customer') AS c(r)
    OUTER APPLY (SELECT TOP (1) s.sku FROM dbo.stock AS s TABLESAMPLE (10 PERCENT) ORDER BY NEWID()) AS pick
    WHERE @node.IsDescendantOf(hierarchyid::GetRoot()) = 1
    OPTION (RECOMPILE, OPTIMIZE FOR (@node UNKNOWN));
    SELECT p.[open], p.[closed] FROM (SELECT status, amount FROM dbo.orders) AS o PIVOT (SUM(amount) FOR status IN ([open], [closed])) AS p;
END
