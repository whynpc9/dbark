-- Run on an empty PostgreSQL 17 fixture. A single session consumes the cache.
CREATE SCHEMA src;
CREATE SCHEMA refused;
CREATE SCHEMA bulk28;

CREATE SEQUENCE src.ticket28 AS integer START WITH 701 INCREMENT BY 3 CACHE 4;
CREATE TABLE src.account28 (
    tenant int, acct int, external_id int,
    PRIMARY KEY (tenant, acct),
    CONSTRAINT external28 UNIQUE NULLS NOT DISTINCT (tenant, external_id));
CREATE TABLE src.bill28 (
    id int PRIMARY KEY DEFAULT nextval('src.ticket28'),
    tenant int NOT NULL, acct int NOT NULL,
    units int NOT NULL, price int NOT NULL DEFAULT 11,
    extended int GENERATED ALWAYS AS (units * price) STORED,
    amount numeric(38,8), posted timestamptz(6), uid uuid, label text, payload bytea,
    CONSTRAINT valid28 CHECK (units > 0),
    CONSTRAINT owner28 FOREIGN KEY (tenant, acct) REFERENCES src.account28 (tenant, acct));
ALTER SEQUENCE src.ticket28 OWNED BY src.bill28.id;
CREATE INDEX sort28 ON src.bill28 (tenant, id DESC);
CREATE TABLE src.heap28 (n int, label text, payload bytea);
CREATE TABLE src.empty28 (id bigint PRIMARY KEY);

INSERT INTO src.account28 VALUES (7,1,NULL),(8,1,NULL);
-- Park-Miller, three draws. Explicit order fixes which row gets each number.
WITH RECURSIVE draws(i,s) AS (
    SELECT 0, {{seed}}::bigint
    UNION ALL SELECT i+1, s*48271 % 2147483647 FROM draws WHERE i < 3
)
INSERT INTO src.bill28 (tenant, acct, units, price, amount, posted, uid, label, payload)
SELECT (ARRAY[7,7,8])[i], 1, (1+s%9)::int, (ARRAY[11,19,7])[i],
    (ARRAY[-123456789012345678901234567890.12345678,0.00000001,NULL])[i],
    (ARRAY['2024-03-01 07:59:59.123456+08'::timestamptz,'2000-01-01 00:00:00+00',NULL])[i],
    CASE WHEN i=1 THEN '00112233-4455-6677-8899-aabbccddeeff'::uuid END,
    (ARRAY['中文🧪é  ','',NULL])[i], (ARRAY[decode('00ff0100','hex'),''::bytea,NULL])[i]
FROM draws WHERE i>0 ORDER BY i;
INSERT INTO src.heap28 VALUES
    (8,'NEVER_LOG',decode('ff00','hex')), (NULL,NULL,NULL), (8,'NEVER_LOG',decode('ff00','hex')),
    (NULL,NULL,NULL), (9,'',''::bytea);

CREATE VIEW src.lines28 AS
    SELECT b.id, a.tenant, b.units, b.extended
    FROM src.bill28 b JOIN src.account28 a ON b.tenant=a.tenant AND b.acct=a.acct;
CREATE VIEW src.totals28 AS
    SELECT tenant, count(*) AS entries, sum(extended) AS total FROM src.lines28 GROUP BY tenant;
CREATE VIEW src.echo28 AS SELECT n FROM src.heap28;

-- Deliberate negative controls, outside the successful scope.
CREATE TABLE refused.account28 (id int PRIMARY KEY);
CREATE TABLE refused."Fold28" (id int PRIMARY KEY);
CREATE TABLE refused.fold28 (id int PRIMARY KEY);
CREATE FUNCTION refused.bias28() RETURNS int LANGUAGE sql IMMUTABLE AS 'SELECT 1';
CREATE TABLE refused.risk28 (
    id int PRIMARY KEY, qty int DEFAULT refused.bias28(), memo text,
    CONSTRAINT unsafe28 CHECK (qty > refused.bias28()));
CREATE UNIQUE INDEX partial28 ON refused.risk28 (memo) WHERE memo IS NOT NULL;
CREATE VIEW refused.unsafe_view28 AS SELECT id, refused.bias28() AS bias FROM refused.risk28;
CREATE TABLE bulk28.limits28 (id int PRIMARY KEY, payload bytea);
INSERT INTO bulk28.limits28 VALUES (1, decode(repeat('5a',1048577),'hex'));
