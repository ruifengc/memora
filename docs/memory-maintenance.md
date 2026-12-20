# Memory maintenance design

Memora serves one user's memory across agents. A new conversation receives a short overview and topic routes. Over time, those routes should lead to a few useful conclusions, even after many agents have recorded overlapping experiences.

The incoming organizer classifies changes, builds topic directories, and updates startup context. The manual Dream pass now supports preview, guarded publication, and invalidation of stale topic syntheses. Scheduling and directory cleanup are design extensions.

## Shared memory review

Manual Dream jobs select never-reviewed notes, changed versions, explicit relation neighbors invalidated by writes and notes due for monthly review. Deep mode bypasses these filters. Each call compares up to six candidates from one scope with up to four retained examples chosen by exact match, explicit links and topic membership. This bounds inference cost and cannot detect every semantic duplicate. Old age alone is insufficient evidence. Review state lives separately from content versions.

The server persists the plan and distilled previews in SQLite. Publication checks versions in one transaction and rejects changing a proposed replacement in the same selection. Rewrites preserve originals and revision history. Archives drop directory membership, invalidate cited context and enqueue refresh. Restore queues classification again. A hard delete removes previews containing the erased note. Protect backups like the database.

## Read path

The startup response continues to provide a short personal and project overview with topic routes. A topic can gain a short, optional synthesis with links to the records supporting it. An agent asking how a project deploys can read the current procedure and rationale together, then open a specific note or original record when it needs details.

The topic response should carry the synthesis and its evidence separately from the current directory entries. Each citation identifies a memory key and the version used to write the synthesis. Timestamp and source metadata help the caller decide when a claim needs checking. A synthesis whose supporting evidence changed is withheld until regenerated. The topic can still return its live entries during that interval.

Query remains the fallback when no route fits. A later ranking experiment can let a model choose from the titles and descriptions of a small candidate set. Keep that experiment independent of topic maintenance so recall quality and maintenance quality can be evaluated separately.

## Write and maintenance paths

The incoming write path continues to make distilled notes searchable immediately. The incremental organizer routes recent changes to topics, and updates the startup overview when the change affects standing guidance.

The separate synthesis endpoint processes one topic in one scope at a time through `POST .../topics/{key}/dream`. Its input is the current topic synthesis and up to 20 existing notes from that directory, with previously cited keys and recent updates first. A later pass can consider relevant notes outside the directory. Use unprocessed changes, explicit corrections, and repeated guidance to prioritize evidence. Source records remain available by reference. Sending a source excerpt to the configured model can be considered separately when the integration explicitly opts in.

Topic synthesis returns a versioned proposal with a topic synthesis and evidence references, or keeps the current synthesis. It can combine overlapping entries in the synthesis and flag a contradiction with both references. A future maintenance pass can also propose changes to membership. Future automatic maintenance could update directory membership and mark a note as superseded after an explicit correction. Query could then favor the current note and an exact read could still show the historical evidence and the replacement key. Erasure of underlying notes and original evidence remains an explicit write operation.

| Evidence | Proposed behavior |
| --- | --- |
| Several notes give the same advice | Publish one concise recommendation with the supporting references. |
| A later note explicitly corrects an earlier conclusion | Update the synthesis and route readers to the correction. Retain the older record for provenance. |
| Two notes disagree and neither establishes a correction | Surface the disagreement with both references. Leave it out of standing guidance. |
| A note is old and its claim still has support | Keep it accessible. Age can affect review priority. |
| A cited note is revised or deleted before publication | Discard the stale proposal and recompute from the current records. |

## Publication and scheduling

Aether produces one bounded proposal outside the database transaction. A caller can publish it through `PUT .../topics/{key}/synthesis` using the preview ETag with `If-Match`. Memora validates the referenced keys and versions, the topic version, and the output size, then applies the synthesis in one transaction. An operation history with affected keys and old and new versions would be useful when maintenance becomes automatic. A model failure or publication conflict leaves live notes available.

A manual job is sufficient to validate the behavior against real project memory. Automatic scheduling can then use elapsed time and the amount of new substantive evidence since the last successful pass. Memora does not track every agent session, so counts of changed notes are an available trigger. Use a per-scope cursor and a bounded work allowance so idle scopes generate no model calls and large scopes make progress over multiple jobs.

## Acceptance cases

1. A topic accumulated overlapping notes from separate sessions. One maintenance pass produces a short explanation with valid source keys. Exact reads still retrieve the underlying notes.
2. A new explicit correction arrives after the model has read the old topic. The stale proposal fails publication. A newly computed synthesis uses the correction.
3. A stable preference remains available after unrelated project notes accumulate. Routine changes do not churn the startup summary.
4. One agent publishes a note and another starts a session. The second agent can follow the topic route, explain the current conclusion, and find supporting evidence without asking the user to restate the history.
5. The configured model is unavailable. Still-valid startup context, topic directories, exact reads and search remain available.
