-- +goose Up
CREATE TABLE domain_events (
    id          uuid PRIMARY KEY,
    type        text        NOT NULL,
    payload     jsonb       NOT NULL,
    occurred_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX domain_events_type_occurred_idx ON domain_events (type, occurred_at);

CREATE TABLE processed_events (
    event_id     uuid        NOT NULL,
    handler      text        NOT NULL,
    processed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (event_id, handler)
);

-- +goose Down
DROP TABLE processed_events;
DROP TABLE domain_events;
