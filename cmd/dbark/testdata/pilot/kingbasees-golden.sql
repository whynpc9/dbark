-- ksql, only before the simulated handoff. Check stored values and compiled results.
SET TIME ZONE 'UTC';
SET search_path=dbark_probe,pg_catalog;
SELECT (SELECT count(*)=2 AND count(external_id)=0 FROM account28 WHERE (tenant,acct) IN ((7,1),(8,1)))
   AND (SELECT count(*)=3 FROM bill28)
   AND EXISTS (SELECT 1 FROM bill28 WHERE id=701 AND units=9 AND price=11 AND extended=99
        AND amount::text='-123456789012345678901234567890.12345678'
        AND posted::text='2024-02-29 23:59:59.123456+00'
        AND uid::text='00112233-4455-6677-8899-aabbccddeeff'
        AND label='中文🧪é  ' AND octet_length(label)=15 AND payload=decode('00ff0100','hex'))
   AND EXISTS (SELECT 1 FROM bill28 WHERE id=704 AND units=9 AND price=19 AND extended=171
        AND amount::text='0.00000001' AND posted='2000-01-01 00:00:00+00'::timestamptz AND uid IS NULL
        AND length(label)=0 AND payload=''::bytea)
   AND EXISTS (SELECT 1 FROM bill28 WHERE id=707 AND units=3 AND price=7 AND extended=21
        AND amount IS NULL AND posted IS NULL AND uid IS NULL AND label IS NULL AND payload IS NULL)
   AND NOT EXISTS (SELECT 1 FROM empty28)
   AND (SELECT count(*)=5 AND count(*) FILTER(WHERE label='NEVER_LOG' AND encode(payload,'hex')='ff00' AND n=8)=2
        AND count(*) FILTER(WHERE n IS NULL AND label IS NULL AND payload IS NULL)=2
        AND count(*) FILTER(WHERE n=9 AND length(label)=0 AND octet_length(payload)=0)=1 FROM heap28)
   AND (SELECT count(*)=3 FROM lines28)
   AND (SELECT count(*)=2 FROM totals28 WHERE (tenant,entries,total) IN ((7,2,270),(8,1,21)))
   AND (SELECT count(*)=5 AND count(*) FILTER(WHERE n IS NULL)=2 AND count(*) FILTER(WHERE n=8)=2
        AND count(*) FILTER(WHERE n=9)=1 FROM echo28)
   AND (SELECT last_value=713 AND NOT is_called FROM ticket28)
   AND pg_get_serial_sequence('dbark_probe.bill28','id')='dbark_probe.ticket28'
   AND (SELECT count(*)=6 AND bool_and(convalidated) FROM pg_constraint
        WHERE conrelid IN ('account28'::regclass,'bill28'::regclass,'empty28'::regclass))
   AND (SELECT count(*)=2 AND bool_and(indisvalid) FROM pg_index WHERE indrelid='bill28'::regclass);
