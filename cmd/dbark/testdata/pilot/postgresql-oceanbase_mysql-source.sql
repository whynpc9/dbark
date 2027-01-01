SET search_path=src;
SELECT (SELECT count(*) FROM bill29)=3
 AND EXISTS(SELECT 1 FROM bill29 WHERE id=701 AND extended=44 AND label='中文🧪é  '
     AND posted='2024-02-29 23:59:59.123456+00' AND encode(payload,'hex')='00ff0100'
     AND amount=-123456789012345678901234567890.12345678)
 AND EXISTS(SELECT 1 FROM bill29 WHERE id=702 AND label='' AND octet_length(payload)=0)
 AND (SELECT sum(extended) FROM recent30)=101
 AND (SELECT count(*) FROM echo29 WHERE n=4 AND memo='NEVER_LOG')=2
 AND (SELECT count(*) FROM echo29 WHERE n IS NULL AND memo IS NULL)=2;
