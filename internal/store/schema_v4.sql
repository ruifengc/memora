-- Relations are explicit, directed and may cross project boundaries.
CREATE TABLE memory_relations (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    source_id INTEGER NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
    target_id INTEGER NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    CHECK(source_id <> target_id),
    UNIQUE(source_id, target_id, kind)
);
CREATE INDEX memory_relations_target ON memory_relations(target_id, id);

-- The revision covers the candidate set, including concurrent new memories.
CREATE TABLE memory_clock (id INTEGER PRIMARY KEY CHECK(id=1), revision INTEGER NOT NULL);
INSERT INTO memory_clock(id, revision) VALUES(1, 0);
CREATE TRIGGER memories_clock_insert AFTER INSERT ON memories BEGIN
    UPDATE memory_clock SET revision=revision+1 WHERE id=1;
END;
CREATE TRIGGER memories_clock_update AFTER UPDATE ON memories BEGIN
    UPDATE memory_clock SET revision=revision+1 WHERE id=1;
END;
CREATE TRIGGER memories_clock_delete AFTER DELETE ON memories BEGIN
    UPDATE memory_clock SET revision=revision+1 WHERE id=1;
END;
CREATE TRIGGER relations_clock_insert AFTER INSERT ON memory_relations BEGIN
    UPDATE memory_clock SET revision=revision+1 WHERE id=1;
END;
CREATE TRIGGER relations_clock_delete AFTER DELETE ON memory_relations BEGIN
    UPDATE memory_clock SET revision=revision+1 WHERE id=1;
END;

-- Retain previous distilled content when an agent or a caller revises it.
CREATE TABLE memory_revisions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    memory_id INTEGER NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
    version TEXT NOT NULL,
    title TEXT NOT NULL,
    text TEXT NOT NULL,
    source TEXT NOT NULL,
    updated_at INTEGER NOT NULL,
    replaced_at INTEGER NOT NULL,
    UNIQUE(memory_id, version)
);
CREATE INDEX memory_revisions_memory ON memory_revisions(memory_id, id);
CREATE TRIGGER memories_archive_before_update BEFORE UPDATE OF title,text,source ON memories
WHEN OLD.title<>NEW.title OR OLD.text<>NEW.text OR OLD.source<>NEW.source BEGIN
    INSERT INTO memory_revisions(memory_id,version,title,text,source,updated_at,replaced_at)
    VALUES(OLD.id,OLD.version,OLD.title,OLD.text,OLD.source,OLD.updated_at,
        CAST(strftime('%s','now') AS INTEGER)*1000) ON CONFLICT DO NOTHING;
END;

-- An input is kept outside search; one memory may accumulate several sources.
CREATE TABLE observations (
    id TEXT PRIMARY KEY,
    fingerprint TEXT NOT NULL,
    agent TEXT NOT NULL,
    session TEXT NOT NULL,
    source TEXT NOT NULL,
    text TEXT NOT NULL,
    original TEXT,
    occurred_at TEXT NOT NULL,
    action TEXT NOT NULL,
    memory_id INTEGER REFERENCES memories(id) ON DELETE CASCADE,
    project TEXT NOT NULL,
    memory_key TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX observations_memory ON observations(memory_id, created_at, id);
CREATE INDEX observations_session ON observations(agent, session, created_at DESC)
    WHERE agent<>'' AND session<>'';

-- Remember also consults the project/topic index and session observations.
CREATE TRIGGER observations_clock_insert AFTER INSERT ON observations BEGIN
    UPDATE memory_clock SET revision=revision+1 WHERE id=1;
END;
CREATE TRIGGER observations_clock_delete AFTER DELETE ON observations BEGIN
    UPDATE memory_clock SET revision=revision+1 WHERE id=1;
END;
CREATE TRIGGER contexts_clock_insert AFTER INSERT ON contexts BEGIN
    UPDATE memory_clock SET revision=revision+1 WHERE id=1;
END;
CREATE TRIGGER contexts_clock_update AFTER UPDATE ON contexts BEGIN
    UPDATE memory_clock SET revision=revision+1 WHERE id=1;
END;
CREATE TRIGGER contexts_clock_delete AFTER DELETE ON contexts BEGIN
    UPDATE memory_clock SET revision=revision+1 WHERE id=1;
END;
CREATE TRIGGER topics_clock_insert AFTER INSERT ON topics BEGIN
    UPDATE memory_clock SET revision=revision+1 WHERE id=1;
END;
CREATE TRIGGER topics_clock_update AFTER UPDATE ON topics BEGIN
    UPDATE memory_clock SET revision=revision+1 WHERE id=1;
END;
CREATE TRIGGER topics_clock_delete AFTER DELETE ON topics BEGIN
    UPDATE memory_clock SET revision=revision+1 WHERE id=1;
END;
CREATE TRIGGER topic_members_clock_insert AFTER INSERT ON topic_members BEGIN
    UPDATE memory_clock SET revision=revision+1 WHERE id=1;
END;
CREATE TRIGGER topic_members_clock_delete AFTER DELETE ON topic_members BEGIN
    UPDATE memory_clock SET revision=revision+1 WHERE id=1;
END;
