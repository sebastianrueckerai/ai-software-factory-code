package hcloudtest

import (
	"fmt"
	"time"
)

// AddServer adds a running server of the name and labels with a primary
// IPv4, as a create would have made it, and
// returns its id.
func (c *Cloud) AddServer(name string, labels map[string]string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := &server{ID: c.id(), Name: name, Status: "running", Labels: labels, Created: time.Now().UTC(),
		ServerType: map[string]any{"name": "cx33"}, Datacenter: map[string]any{"location": map[string]any{"name": "fsn1"}}}
	id := c.id()
	s.PublicNet = map[string]any{"ipv4": map[string]any{"id": id, "ip": fmt.Sprintf("203.0.113.%d", id%250+1)}, "firewalls": []any{}}
	c.servers[s.ID] = s
	return s.ID
}
