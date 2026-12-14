DROP TABLE IF EXISTS presence;
DROP TABLE IF EXISTS nodes;
CREATE TABLE nodes (
    id uuid PRIMARY KEY,
    started_at timestamptz NOT NULL DEFAULT now(),
    heartbeat_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT, INSERT, UPDATE, DELETE ON nodes TO parley_app;
CREATE TABLE presence (
    app_id uuid NOT NULL,
    user_id text NOT NULL,
    node_id uuid NOT NULL,
    sockets integer NOT NULL,
    foreground boolean NOT NULL DEFAULT true,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, user_id, node_id)
);
CREATE INDEX presence_node ON presence (node_id);
GRANT SELECT, INSERT, UPDATE, DELETE ON presence TO parley_app;
