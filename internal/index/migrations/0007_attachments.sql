-- How many files a message carries, as the reader lists them. NULL for mail
-- archived before this column: sync counts it once, from the files.
ALTER TABLE messages ADD COLUMN attachments INTEGER;
