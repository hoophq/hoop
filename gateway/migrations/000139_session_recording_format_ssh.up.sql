-- Since 000126, SSH recordings were marked raw despite containing replayable
-- SSH frames. Leave sidecar sessions raw: they contain statements, not frames.
UPDATE private.sessions
SET recording_format = 'ssh'
WHERE recording_format = 'raw'
  AND verb = 'connect'
  AND connection_type = 'application'
  AND connection_subtype IN ('ssh', 'ssh-local', 'git', 'github')
  AND origin IS DISTINCT FROM 'sidecar';
