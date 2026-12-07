CREATE TABLE IF NOT EXISTS memories (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project TEXT NOT NULL,
    key TEXT NOT NULL,
    title TEXT NOT NULL,
    text TEXT NOT NULL,
    source TEXT NOT NULL,
    original TEXT,
    version TEXT NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE (project, key)
);
CREATE INDEX IF NOT EXISTS memories_recent ON memories (project, updated_at DESC, id DESC);

CREATE VIRTUAL TABLE IF NOT EXISTS memory_search USING fts5 (
    title, text, content='memories', content_rowid='id', tokenize='trigram'
);
CREATE TRIGGER IF NOT EXISTS memories_insert AFTER INSERT ON memories BEGIN
    INSERT INTO memory_search(rowid, title, text) VALUES (new.id, new.title, new.text);
END;
CREATE TRIGGER IF NOT EXISTS memories_delete AFTER DELETE ON memories BEGIN
    INSERT INTO memory_search(memory_search, rowid, title, text)
    VALUES ('delete', old.id, old.title, old.text);
END;
CREATE TRIGGER IF NOT EXISTS memories_update AFTER UPDATE ON memories BEGIN
    INSERT INTO memory_search(memory_search, rowid, title, text)
    VALUES ('delete', old.id, old.title, old.text);
    INSERT INTO memory_search(rowid, title, text) VALUES (new.id, new.title, new.text);
END;

CREATE TABLE IF NOT EXISTS contexts (
    project TEXT PRIMARY KEY,
    text TEXT NOT NULL,
    version TEXT NOT NULL,
    valid INTEGER NOT NULL DEFAULT 1,
    updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS context_refs (
    scope TEXT NOT NULL REFERENCES contexts(project) ON DELETE CASCADE,
    memory_id INTEGER NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
    PRIMARY KEY(scope, memory_id)
);
CREATE INDEX IF NOT EXISTS context_refs_memory ON context_refs(memory_id);

CREATE TABLE IF NOT EXISTS refresh (
    project TEXT PRIMARY KEY,
    generation INTEGER NOT NULL,
    published INTEGER NOT NULL DEFAULT 0,
    due INTEGER NOT NULL,
    failures INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS refresh_due ON refresh(due) WHERE generation > published;
