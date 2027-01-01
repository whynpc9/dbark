-- psql. No calls to nextval or dbark codecs. A false or null result is a failure.
SELECT (SELECT count(*)=2 AND count(external_id)=0 FROM src.account28)
   AND (SELECT count(*)=3 AND array_agg(id ORDER BY id)=ARRAY[701,704,707]
        AND array_agg(units ORDER BY id)=ARRAY[9,9,3]
        AND array_agg(extended ORDER BY id)=ARRAY[99,171,21] FROM src.bill28)
   AND (SELECT amount=-123456789012345678901234567890.12345678
        AND posted='2024-02-29 23:59:59.123456Z'::timestamptz
        AND uid='00112233-4455-6677-8899-aabbccddeeff'::uuid
        AND encode(convert_to(label,'UTF8'),'hex')='e4b8ade69687f09fa7aa65cc812020'
        AND encode(payload,'hex')='00ff0100' FROM src.bill28 WHERE id=701)
   AND (SELECT amount=0.00000001 AND label='' AND octet_length(payload)=0 FROM src.bill28 WHERE id=704)
   AND (SELECT amount IS NULL AND posted IS NULL AND uid IS NULL AND label IS NULL AND payload IS NULL FROM src.bill28 WHERE id=707)
   AND (SELECT count(*)=0 FROM src.empty28)
   AND (SELECT count(*)=5 AND count(*) FILTER (WHERE n=8 AND label='NEVER_LOG' AND payload=decode('ff00','hex'))=2
        AND count(*) FILTER (WHERE n IS NULL AND label IS NULL AND payload IS NULL)=2
        AND count(*) FILTER (WHERE n=9 AND label='' AND payload=''::bytea)=1 FROM src.heap28)
   AND (SELECT count(*)=3 FROM src.lines28)
   AND (SELECT count(*)=2 AND sum(total)=291 AND min(total)=21 AND max(total)=270 FROM src.totals28)
   AND (SELECT count(*)=5 AND count(n)=3 AND sum(n)=25 FROM src.echo28)
   AND (SELECT is_called AND last_value=710 FROM src.ticket28)
   AND (SELECT octet_length(payload)=1048577 FROM bulk28.limits28);
