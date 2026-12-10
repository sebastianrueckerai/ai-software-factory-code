-- size: the track step replaced a card's size, and no release reads it.
ALTER TABLE tasks DROP COLUMN IF EXISTS size;
