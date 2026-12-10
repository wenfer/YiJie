ALTER TABLE delivery_traces ADD COLUMN device TEXT NOT NULL DEFAULT '';
ALTER TABLE delivery_traces ADD COLUMN codec TEXT NOT NULL DEFAULT '';
DELETE FROM delivery_traces WHERE decision = 'direct';
