package store

import (
	"context"
	"encoding/json"
	"maps"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func emailKey(user centerpolicy.Subject) string {
	key, _ := json.Marshal([2]string{user.Issuer, user.ID})
	return string(key)
}

// RecordEmail updates display metadata only, never a grant or its revision.
func (j *JSON) RecordEmail(ctx context.Context, user centerpolicy.Subject, email string) error {
	if !validSubject(user) || len(email) > 320 {
		return storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return err
	}
	key := emailKey(user)
	if j.state.UserEmails[key] == email {
		return nil
	}
	next := j.state
	next.UserEmails = make(map[string]string, len(j.state.UserEmails)+1)
	maps.Copy(next.UserEmails, j.state.UserEmails)
	if email == "" {
		delete(next.UserEmails, key)
	} else {
		next.UserEmails[key] = email
	}
	return j.publish(next)
}
