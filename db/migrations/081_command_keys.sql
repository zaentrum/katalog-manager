-- 081_command_keys.sql — the keys of the calls of commands (idempotent).
--
-- A command that declares a key is called with one, in the header
-- Idempotency-Key (change R.C31). The service writes it down before it begins,
-- and a second call with it does nothing: it is answered what the first call
-- was. Kept for 7 days:
--   caller       automation, or person:<the token's subject>: a key is its
--                caller's alone
--   key          the call's key
--   request      the SHA-256 of the request it came with, hex: another request
--                with it is refused
--   command      an automation's command, as its pass names it
--   actor        whose it is: an automation's full name, or the person
--   holder       the one execution that may write its answer
--   startedat    when the first call came, from which the 7 days count
--   seenat       when the call that runs last said so; one that has not for a
--                minute broke off, and what it did is not known
--   status, contenttype, body
--                the first call's answer; status null until there is one
-- A call that is carried out never runs again for its key, answered or not.
-- Rows older than 7 days go with a later call. Nobody but katalog-manager
-- reads the table.
--
-- Lowercase identifiers, like every com_nalet_katalog_* table.
CREATE TABLE IF NOT EXISTS com_nalet_katalog_commandkeys (
  caller      VARCHAR(300)  NOT NULL,
  key         VARCHAR(700)  NOT NULL,
  request     VARCHAR(64)   NOT NULL,
  command     VARCHAR(100)  NOT NULL,
  actor       VARCHAR(300)  NOT NULL,
  holder      VARCHAR(32)   NOT NULL,
  startedat   TIMESTAMPTZ   NOT NULL DEFAULT now(),
  seenat      TIMESTAMPTZ   NOT NULL DEFAULT now(),
  status      INTEGER,
  contenttype VARCHAR(255),
  body        BYTEA,
  PRIMARY KEY (caller, key)
);

CREATE INDEX IF NOT EXISTS ix_commandkeys_started ON com_nalet_katalog_commandkeys (startedat);
