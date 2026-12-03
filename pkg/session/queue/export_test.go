package queue

import "time"

func NewULIDForTest(t time.Time) string { return newULID(t) }
