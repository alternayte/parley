-- The public key of another instance that signed an anchor of an imported app (REQ-OPS-005). Null: this instance.
ALTER TABLE record_anchors ADD COLUMN public_key bytea;
