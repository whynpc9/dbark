CREATE TABLE dbo.PriceList (sku int NOT NULL PRIMARY KEY, cents int NULL)
CREATE TABLE dbo.PriceChanges (sku int NOT NULL PRIMARY KEY, before_cents int NULL, after_cents int NULL)
