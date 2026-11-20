package adminapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/clerk/clerk-sdk-go/v2"
	"github.com/clerk/clerk-sdk-go/v2/user"
)

// ErrUserNotFound is returned by a Directory when Clerk has no such user.
var ErrUserNotFound = errors.New("user not found")

// Profile is the part of a Clerk user the dashboard shows. Email stays out of logs and the
// audit table.
type Profile struct {
	ID         string     `json:"id"`
	Email      string     `json:"email"`
	Name       string     `json:"name"`
	ImageURL   string     `json:"imageUrl,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastSignIn *time.Time `json:"lastSignInAt"`
	Banned     bool       `json:"banned"`
}

// Directory is the slice of the Clerk Backend API the admin handlers use.
type Directory interface {
	// List pages users newest first; banned narrows to banned users.
	List(ctx context.Context, query string, banned bool, offset, limit int) ([]Profile, int, error)
	// ListByIDs returns the profiles of ids (at most 100) that exist, in no particular order.
	ListByIDs(ctx context.Context, ids []string) ([]Profile, error)
	// Count counts all users, or only banned ones.
	Count(ctx context.Context, banned bool) (int, error)
	Get(ctx context.Context, id string) (Profile, error)
	Ban(ctx context.Context, id string) (Profile, error)
	Unban(ctx context.Context, id string) (Profile, error)
}

// ClerkDirectory calls Clerk with the process key set by clerk.SetKey.
type ClerkDirectory struct{}

func (ClerkDirectory) List(ctx context.Context, query string, banned bool, offset, limit int) ([]Profile, int, error) {
	params := &user.ListParams{OrderBy: clerk.String("-created_at")}
	params.Limit = clerk.Int64(int64(limit))
	params.Offset = clerk.Int64(int64(offset))
	if query != "" {
		params.Query = clerk.String(query)
	}
	if banned {
		params.Banned = clerk.Bool(true)
	}
	list, err := user.List(ctx, params)
	if err != nil {
		return nil, 0, err
	}
	return profilesFrom(list.Users), int(list.TotalCount), nil
}

func (ClerkDirectory) ListByIDs(ctx context.Context, ids []string) ([]Profile, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	params := &user.ListParams{UserIDs: ids}
	params.Limit = clerk.Int64(int64(len(ids)))
	list, err := user.List(ctx, params)
	if err != nil {
		return nil, err
	}
	return profilesFrom(list.Users), nil
}

func (ClerkDirectory) Count(ctx context.Context, banned bool) (int, error) {
	params := &user.ListParams{}
	if banned {
		params.Banned = clerk.Bool(true)
	}
	n, err := user.Count(ctx, params)
	if err != nil {
		return 0, err
	}
	return int(n.TotalCount), nil
}

func profilesFrom(users []*clerk.User) []Profile {
	out := make([]Profile, 0, len(users))
	for _, u := range users {
		out = append(out, profileFrom(u))
	}
	return out
}

func (ClerkDirectory) Get(ctx context.Context, id string) (Profile, error) {
	return wrap(user.Get(ctx, id))
}

func (ClerkDirectory) Ban(ctx context.Context, id string) (Profile, error) {
	return wrap(user.Ban(ctx, id))
}

func (ClerkDirectory) Unban(ctx context.Context, id string) (Profile, error) {
	return wrap(user.Unban(ctx, id))
}

func wrap(u *clerk.User, err error) (Profile, error) {
	if err != nil {
		var apiErr *clerk.APIErrorResponse
		if errors.As(err, &apiErr) && apiErr.HTTPStatusCode == http.StatusNotFound {
			return Profile{}, ErrUserNotFound
		}
		return Profile{}, err
	}
	return profileFrom(u), nil
}

func profileFrom(u *clerk.User) Profile {
	p := Profile{ID: u.ID, Banned: u.Banned, CreatedAt: time.UnixMilli(u.CreatedAt).UTC()}
	if u.ImageURL != nil {
		p.ImageURL = *u.ImageURL
	}
	if u.LastSignInAt != nil {
		t := time.UnixMilli(*u.LastSignInAt).UTC()
		p.LastSignIn = &t
	}
	for _, e := range u.EmailAddresses {
		if e != nil && (p.Email == "" || (u.PrimaryEmailAddressID != nil && e.ID == *u.PrimaryEmailAddressID)) {
			p.Email = e.EmailAddress
		}
	}
	var first, last string
	if u.FirstName != nil {
		first = *u.FirstName
	}
	if u.LastName != nil {
		last = *u.LastName
	}
	switch {
	case first != "" && last != "":
		p.Name = first + " " + last
	default:
		p.Name = first + last
	}
	return p
}
