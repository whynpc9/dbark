CREATE FUNCTION dbo.fn_calendar (@from date, @days int)
RETURNS @result TABLE (day date NOT NULL PRIMARY KEY, weekend bit NOT NULL DEFAULT (0), label varchar(10))
WITH SCHEMABINDING
AS
BEGIN
    DECLARE @i int = 0;
    WHILE @i < @days
    BEGIN
        INSERT INTO @result (day, weekend, label)
        VALUES (DATEADD(day, @i, @from), IIF(DATEPART(weekday, DATEADD(day, @i, @from)) IN (1, 7), 1, 0), CHAR(65 + @i % 26));
        SET @i += 1;
    END;
    RETURN;
END;
