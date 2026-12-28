-- +goose Up
-- Subtitles (S4 PR 5). Each recording has its own, per site language: cue
-- times match one recording. subtitles_rev counts changes, so a packaging
-- run can tell whether it packaged the latest ones. A repack job only
-- packages a ready recording again (new subtitles); it goes first in the
-- queue. copied_from is the recording a copy came from (the copy button,
-- a reencode); changes there reach the copy while it is not the
-- watched one. NULL: uploaded for this recording. copy_behind: a change
-- there did not fit this recording's length, so the copy is older.
CREATE TABLE asset_subtitles (
    asset_id    uuid        NOT NULL REFERENCES assets (id) ON DELETE CASCADE,
    lang        text        NOT NULL,
    body        text        NOT NULL,
    cues        int         NOT NULL,
    last_end_ms bigint      NOT NULL,
    uploaded_by uuid        NULL,
    updated_at  timestamptz NOT NULL,
    copied_from uuid        NULL REFERENCES assets (id) ON DELETE SET NULL,
    copy_behind boolean     NOT NULL DEFAULT false,
    PRIMARY KEY (asset_id, lang)
);
CREATE INDEX asset_subtitles_copied_from ON asset_subtitles (copied_from) WHERE copied_from IS NOT NULL;
ALTER TABLE assets ADD COLUMN subtitles_rev int NOT NULL DEFAULT 0;
ALTER TABLE encoding_jobs ADD COLUMN kind text NOT NULL DEFAULT 'encode' CHECK (kind IN ('encode', 'repack'));

-- +goose Down
-- A PR 4 encoder would encode a ready recording again for a repack job:
-- cancel those first.
UPDATE encoding_jobs SET state = 'cancelled', error_code = 'cancelled', finished_at = now(),
    lease_owner = NULL, lease_token = NULL, lease_until = NULL, eta_seconds = NULL
WHERE kind = 'repack' AND state IN ('queued', 'running');
ALTER TABLE encoding_jobs DROP COLUMN kind;
ALTER TABLE assets DROP COLUMN subtitles_rev;
DROP TABLE asset_subtitles;
