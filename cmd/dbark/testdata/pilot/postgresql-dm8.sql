-- Disposable PostgreSQL database with UTC instants and exact decimal text.
CREATE SCHEMA src;
CREATE SEQUENCE src.ticket29 AS integer START WITH 701 INCREMENT BY 1 CACHE 1;
CREATE TABLE src.account29 (
  id integer PRIMARY KEY, external_id integer,
  CONSTRAINT external29 UNIQUE NULLS NOT DISTINCT(external_id));
CREATE TABLE src.bill29 (
  id integer PRIMARY KEY DEFAULT nextval('src.ticket29'),
  acct integer NOT NULL, units integer NOT NULL, price integer NOT NULL,
  extended integer GENERATED ALWAYS AS (units * price) STORED, amount numeric(38,8),
  posted timestamptz(6), label text, payload bytea,
  CONSTRAINT owner29 FOREIGN KEY(acct) REFERENCES src.account29(id),
  CONSTRAINT valid29 CHECK(units>0));
CREATE INDEX sort29 ON src.bill29(acct,id DESC);
CREATE TABLE src.heap29(n integer, memo varchar(16));
CREATE TABLE src.empty29(id bigint PRIMARY KEY);
INSERT INTO src.account29 VALUES (7,NULL),(8,8);
INSERT INTO src.bill29(acct,units,price,amount,posted,label,payload)
VALUES (7,1+{{seed}}*48271%9,11,-123456789012345678901234567890.12345678,'2024-03-01 07:59:59.123456+08','中文🧪é  ',decode('00ff0100','hex'));
INSERT INTO src.bill29(acct,units,price,amount,posted,label,payload)
VALUES (7,3,19,0.00000001,'2000-01-01 00:00:00+00','',''::bytea);
INSERT INTO src.bill29(acct,units,price) VALUES(8,2,7);
INSERT INTO src.heap29 VALUES (4,'NEVER_LOG'),(NULL,NULL),(4,'NEVER_LOG'),(NULL,NULL),(0,'');
CREATE VIEW src.lines29 AS
 SELECT b.id,a.id AS acct,b.extended
 FROM src.bill29 b JOIN src.account29 a ON b.acct=a.id;
CREATE VIEW src.totals29 AS
 SELECT acct,COUNT(*) AS pieces,SUM(extended) AS total FROM src.lines29 GROUP BY acct;
CREATE VIEW src.echo29 AS SELECT n,memo FROM src.heap29;
