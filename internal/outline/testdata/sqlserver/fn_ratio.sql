CREATE FUNCTION dbo.fn_ratio(@a int, @b int) RETURNS decimal(19,6)
BEGIN
  RETURN IIF(@b = 0, NULL, CASE WHEN @a < 0 THEN -1 * ABS(@a) ELSE @a END / CONVERT(decimal(19,6), @b))
END
