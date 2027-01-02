-- 阶梯折扣。Comments in front of CREATE are part of the module text.
CREATE FUNCTION dbo.fn_discount (@amount decimal(19,4), @tier char(1))
RETURNS decimal(9,4)
AS
BEGIN
    DECLARE @rate decimal(9,4) = 0;
    IF @amount IS NULL
        RETURN NULL;
    IF @amount >= 10000
        SET @rate = 0.10;
    ELSE IF @amount >= 1000
        SET @rate = 0.05;
    ELSE
        SET @rate = 0.01;
    RETURN @rate + CASE @tier WHEN 'A' THEN 0.02 WHEN 'B' THEN 0.01 END;
END
