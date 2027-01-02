CREATE TABLE dbo.Instalments (
    id int NOT NULL PRIMARY KEY,
    customer_id int NOT NULL,
    due_day int NOT NULL,
    paid int NOT NULL,
    cents int NULL
)
