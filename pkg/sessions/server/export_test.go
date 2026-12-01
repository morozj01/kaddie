package server

func (a *App) Kill() { a.fatal(ErrLeaseLost) }
