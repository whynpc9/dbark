CREATE TABLE dbo.StockBins (
    id int NOT NULL PRIMARY KEY,
    rack_id int NOT NULL,
    locked int NOT NULL,
    qty int NOT NULL
)
