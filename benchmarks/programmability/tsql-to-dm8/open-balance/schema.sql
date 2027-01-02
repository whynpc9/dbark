CREATE TABLE dbo.Receivables (
    id int NOT NULL PRIMARY KEY,
    customer_id int NOT NULL,
    due_day int NOT NULL,
    reversed int NOT NULL,
    cents bigint NULL
)
