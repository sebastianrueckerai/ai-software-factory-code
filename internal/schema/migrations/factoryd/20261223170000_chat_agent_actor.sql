-- The project agent's act in a human's chat turn names the agent as the
-- event's actor and the human as turn_of; the rows written before name
-- the human as the actor with decider agent.
UPDATE events SET actor = 'factory-chat', detail = detail || jsonb_build_object('turn_of', actor)
WHERE via = 'chat' AND detail->>'decider' = 'agent' AND actor <> 'factory-chat';
