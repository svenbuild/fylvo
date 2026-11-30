-- Fylvo: what an upload started from: the version the file had ('' for a new file), and what
-- tells the content that was sent from any other.
ALTER TABLE upload_sessions ADD COLUMN previous TEXT;
ALTER TABLE upload_sessions ADD COLUMN content TEXT;
