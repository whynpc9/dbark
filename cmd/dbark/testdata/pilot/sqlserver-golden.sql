-- An independent oracle, evaluated via sqlcmd, without dbark decoding.
SELECT CASE WHEN
 (SELECT COUNT(*) FROM dbark8.dbo.bill24)=3
 AND EXISTS (SELECT 1 FROM dbark8.dbo.bill24 WHERE id=701 AND units=2 AND extended=22
   AND CONVERT(VARCHAR(64),amount)='-123456789012345678901234567890.12345678'
   AND CONVERT(VARCHAR(32),stamp,126)='2024-02-29T23:59:59.1234567'
   AND CONVERT(VARBINARY(80),label)=CONVERT(VARBINARY(80),N'中文🧪é  ') AND payload=0x00FF0100)
 AND EXISTS (SELECT 1 FROM dbark8.dbo.bill24 WHERE id=702 AND units=1 AND extended=19
   AND amount=0.00000001 AND DATALENGTH(label)=0 AND DATALENGTH(payload)=0)
 AND EXISTS (SELECT 1 FROM dbark8.dbo.bill24 WHERE id=703 AND units=4 AND extended=28
   AND amount IS NULL AND stamp IS NULL AND label IS NULL AND payload IS NULL)
 AND EXISTS (SELECT 1 FROM dbark8.dbo.lines24 WHERE id=701 AND client_id=41 AND m=0 AND d=1073741824 AND r=0)
 AND EXISTS (SELECT 1 FROM dbark8.dbo.totals24 WHERE client_id=41 AND n=2 AND total=41)
 AND EXISTS (SELECT 1 FROM dbark8.dbo.totals24 WHERE client_id=42 AND n=1 AND total=28)
 AND (SELECT COUNT(*) FROM dbark8.dbo.echo24 WHERE n=708824913 AND raw24=0xFF00)=2
 AND (SELECT COUNT(*) FROM dbark8.dbo.echo24 WHERE n IS NULL AND raw24 IS NULL)=2
 AND (SELECT COUNT(*) FROM dbark8.dbo.echo24 WHERE n=0 AND DATALENGTH(raw24)=0)=1
 AND (SELECT COUNT(*) FROM dbark8.dbo.empty24)=0
 AND (SELECT DATALENGTH(payload) FROM dbark8.rejected.large24)=16777217
 AND (SELECT CONVERT(INT,last_used_value) FROM dbark8.sys.sequences WHERE name='ticket24')=703
 THEN 1 ELSE 0 END
