package server

// Kill stops the process the way a crash does: no handover, no flush, and
// every request NotLeader from now on.
func (a *App) Kill() { a.fatal(ErrLeaseLost) }
