package hub

// Queue is the titles of what is queued on a target, in order, and which of them is the current
// one (−1: nothing). The page's state says only how many there are and what comes next; the panel
// beside the piano can ask for the list.
func (h *Hub) Queue(target, user string) (titles []string, index int, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	d, err := h.find(target, user)
	if err != nil {
		return nil, 0, err
	}
	titles = make([]string, 0, len(d.queue))
	for _, p := range d.queue {
		titles = append(titles, p.Title)
	}
	return titles, d.index, nil
}
