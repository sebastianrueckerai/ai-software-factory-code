-- A plan draft goes with its task's end, done or closed: the drafts of
-- tasks that already ended go now, their items by the cascade.
DELETE FROM plan_drafts d USING tasks t WHERE t.id = d.task_id AND t.status IN ('done', 'closed');
