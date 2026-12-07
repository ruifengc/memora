ALTER TABLE refresh ADD COLUMN manual_generation INTEGER NOT NULL DEFAULT 0;

CREATE TABLE pending_memories (
    project TEXT NOT NULL REFERENCES refresh(project) ON DELETE CASCADE,
    key TEXT NOT NULL,
    generation INTEGER NOT NULL,
    deleted INTEGER NOT NULL,
    PRIMARY KEY (project, key)
);
CREATE INDEX pending_memory_order ON pending_memories (project, generation, key);

CREATE TABLE topics (
    id INTEGER PRIMARY KEY,
    project TEXT NOT NULL,
    key TEXT NOT NULL,
    title TEXT NOT NULL,
    description TEXT NOT NULL,
    version TEXT NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE (project, key)
);
CREATE TABLE topic_members (
    topic_id INTEGER NOT NULL REFERENCES topics(id) ON DELETE CASCADE,
    memory_id INTEGER NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
    PRIMARY KEY (topic_id, memory_id)
);
CREATE INDEX topic_members_memory ON topic_members (memory_id);

-- Existing memories can be categorized on the next worker run. An existing
-- startup snapshot keeps its text until new evidence arrives.
INSERT INTO refresh(project, generation, due)
SELECT project, 1, 0 FROM memories GROUP BY project
ON CONFLICT(project) DO UPDATE SET generation=generation+1, due=0;
INSERT INTO pending_memories(project, key, generation, deleted)
SELECT m.project, m.key, r.generation, 0 FROM memories m JOIN refresh r USING(project);
UPDATE refresh SET manual_generation=generation WHERE project IN (SELECT project FROM contexts);
UPDATE refresh SET published=generation WHERE project NOT IN (SELECT project FROM pending_memories);
