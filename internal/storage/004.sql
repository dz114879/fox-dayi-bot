-- NULL keeps existing cases on their original guild, independent of new routing.
ALTER TABLE cases ADD COLUMN management_guild TEXT;
PRAGMA user_version=4;
