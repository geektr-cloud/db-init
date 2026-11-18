-- Enable pgvector in the default database so e2e tests only need to create
-- their own tables/indexes.
CREATE EXTENSION IF NOT EXISTS vector;
