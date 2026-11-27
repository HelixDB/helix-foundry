-- The eval-only table file of the planted Acme set (local/acme/eval/crm_accounts.csv) as a table of the eval
-- database: every column text, as a table file's are read.
CREATE TABLE crm_accounts (
  account_id text NOT NULL,
  name text,
  industry text,
  country text,
  PRIMARY KEY (account_id)
);
COPY crm_accounts FROM '/eval/crm_accounts.csv' WITH (FORMAT csv, HEADER true);
