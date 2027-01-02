CREATE TABLE dbo.customers (id int PRIMARY KEY, name nvarchar(64), tier char(1), credit decimal(19,4));
CREATE TABLE dbo.orders (id int IDENTITY(1,1) PRIMARY KEY, cid int, qty int, amount decimal(19,4), status varchar(10), placed datetime2);
CREATE TABLE dbo.stock (sku int PRIMARY KEY, qty int);
CREATE TABLE dbo.audit_log (id int IDENTITY(1,1), entity varchar(30), entity_id int, op char(1), note nvarchar(400), at datetime2 DEFAULT SYSUTCDATETIME());
GO
CREATE VIEW dbo.v_open_orders AS SELECT id, cid, amount FROM dbo.orders WHERE status = 'open';
GO
CREATE TABLE dbo.queue (id int, done int);
