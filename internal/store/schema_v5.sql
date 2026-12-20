ALTER TABLE memories ADD COLUMN archived INTEGER NOT NULL DEFAULT 0;
CREATE VIEW active_memories AS SELECT * FROM memories WHERE archived=0;
CREATE TABLE dream_reviews (
 memory_id INTEGER PRIMARY KEY REFERENCES memories(id) ON DELETE CASCADE,
 reviewed_version TEXT NOT NULL, reviewed_at INTEGER NOT NULL, next_review_at INTEGER NOT NULL
);
CREATE TABLE dream_jobs (
 id TEXT PRIMARY KEY, state TEXT NOT NULL, cursor INTEGER NOT NULL, data TEXT NOT NULL
);
CREATE UNIQUE INDEX dream_running ON dream_jobs(state) WHERE state='running';
CREATE TRIGGER dream_related AFTER UPDATE OF version ON memories BEGIN
 DELETE FROM dream_reviews WHERE memory_id IN (
 SELECT target_id FROM memory_relations WHERE source_id=new.id UNION
 SELECT source_id FROM memory_relations WHERE target_id=new.id);
END;
CREATE TRIGGER dream_link AFTER INSERT ON memory_relations BEGIN
 DELETE FROM dream_reviews WHERE memory_id IN (new.source_id,new.target_id);
END;
CREATE TRIGGER dream_unlink AFTER DELETE ON memory_relations BEGIN
 DELETE FROM dream_reviews WHERE memory_id IN (old.source_id,old.target_id);
END;
-- Do not retain preview copies after explicit erasure.
CREATE TRIGGER dream_erase BEFORE DELETE ON memories BEGIN
 DELETE FROM dream_jobs WHERE EXISTS (
 SELECT 1 FROM json_each(data,'$.changes') c WHERE
 (json_extract(c.value,'$.before.key')=old.key AND coalesce(json_extract(c.value,'$.before.project'),'')=old.project)
 OR (json_extract(c.value,'$.evidence.key')=old.key AND coalesce(json_extract(c.value,'$.evidence.project'),'')=old.project));
END;
