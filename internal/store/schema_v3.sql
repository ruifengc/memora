CREATE TABLE topic_syntheses (
    topic_id INTEGER PRIMARY KEY REFERENCES topics(id) ON DELETE CASCADE,
    text TEXT NOT NULL,
    evidence TEXT NOT NULL CHECK (json_valid(evidence)),
    updated_at INTEGER NOT NULL
);
