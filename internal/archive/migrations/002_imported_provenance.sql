-- Migration 002: provenance for imported sources (issue #248).
--
-- A run may start from material another service already collected instead of
-- researching from scratch. Two things have to survive that hand-over:
-- which service delivered the record, and when that service says the article
-- was published.
--
-- Both were previously squeezed into the free-form metadata map, which is the
-- wrong place for them: selecting "the imported material of this day" is a
-- query, and a query over a JSON blob is a scan of every document in the
-- archive. Imported material is expected to run to tens of thousands of
-- records, so the two fields get columns of their own.
--
-- They are NOT NULL DEFAULT '' rather than nullable: an existing document
-- has no origin and no published date, and '' is the honest value for both.
-- A nullable column would make every reader ask whether NULL means "unknown"
-- or "not filled in yet", and the answer would be the same either way.

ALTER TABLE documents ADD COLUMN origin TEXT NOT NULL DEFAULT '';
ALTER TABLE documents ADD COLUMN published_at TEXT NOT NULL DEFAULT '';

-- The selection a recipe's material reference performs: one service's
-- material for one day. The origin leads the index because it is the
-- higher-selectivity filter — an archive holds many services and few days.
CREATE INDEX IF NOT EXISTS idx_documents_origin_published
    ON documents(origin, published_at);