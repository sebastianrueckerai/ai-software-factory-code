-- The role the factory's gate reads the database as, pgbouncer's login for
-- the agents of the factory's own projects: every table of the schema but
-- the credential columns. console_sessions gets nothing, and the six tables
-- that hold a credential, or a column carrying one under another name (a
-- chat message's proposal and tool_calls hold the press capability), get
-- their columns one by one. The seed creates the role outside the
-- migrations, so this grants only when the role is there. A migration
-- applies once: the role must exist before the first boot that applies this
-- file, or its row leaves schema_migrations and a boot applies it again.
-- This set applies last, once every table exists.
DO $$
BEGIN
  IF EXISTS (SELECT FROM pg_roles WHERE rolname = 'factory_reader') THEN
    GRANT USAGE ON SCHEMA public TO factory_reader;
    GRANT SELECT ON ALL TABLES IN SCHEMA public TO factory_reader;
    REVOKE SELECT ON chat_messages, chat_proposals, chat_tokens, console_sessions, live_sessions, project_mirrors, projects
      FROM factory_reader;
    GRANT SELECT (name, read_token_hash, hook_secret_hash, created_at, updated_at, host_key_hash, ready_at, staging_hash)
      ON projects TO factory_reader;
    GRANT SELECT (project, direction, remote, username, state, last_error, last_update, updated_at, mode, since, synced, sync_result, pr)
      ON project_mirrors TO factory_reader;
    GRANT SELECT (task_id, session_id, namespace, pod, started_at, deadline, lines, spent_at_start, owner, activity, time_added_ns,
      budget_eur, pod_uid, node, boot_id, stopping_at, running_at) ON live_sessions TO factory_reader;
    GRANT SELECT (kind, repository, login, tool, args, description, expires_at, used_at, created_at, conversation, choice, pool)
      ON chat_proposals TO factory_reader;
    GRANT SELECT (id, repository, login, role, content, at, conversation, kind, choices, decider, task_id, repeats, queued,
      birth_kind, cut, moments, cards, presses) ON chat_messages TO factory_reader;
    GRANT SELECT (id, login, repository, name, conversation, created_at, expires_at, last_used, revoked_at) ON chat_tokens TO factory_reader;
  END IF;
END $$;
