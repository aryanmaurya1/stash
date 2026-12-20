package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"
	"time"
)

var shareAdjectives = []string{
	"Aggressive", "Anxious", "Awkward", "Baffled", "Bamboozled", "Bizarre",
	"Blessed", "Bouncy", "Burnt", "Caffeinated", "Chaotic", "Cheeky",
	"Chonky", "Clumsy", "Confused", "Cosmic", "Cranky", "Crispy",
	"Crunchy", "Cursed", "Dapper", "Defiant", "Delirious", "Dizzy",
	"Dramatic", "Dripping", "Dubious", "Eccentric", "Existential", "Fancy",
	"Feral", "Fermented", "Flabbergasted", "Floppy", "Fluffy", "Frantic",
	"Frosty", "Furious", "Giggling", "Glitchy", "Goofy", "Greasy",
	"Grumpy", "Hangry", "Haunted", "Hyper", "Illegal", "Impulsive",
	"Indecisive", "Infamous", "Jittery", "Jolly", "Judgmental", "Lopsided",
	"Loud", "Lukewarm", "Majestic", "Melancholy", "Menacing", "Mighty",
	"Mischievous", "Moist", "Moody", "Mysterious", "Nervous", "Noisy",
	"Oblivious", "Ominous", "Outrageous", "Overcooked", "Panicked", "Paranoid",
	"Peculiar", "Petty", "Philosophical", "Plump", "Pompous", "Possessed",
	"Reckless", "Reluctant", "Rowdy", "Salty", "Sarcastic", "Sassy",
	"Saucy", "Scandalous", "Scrappy", "Shady", "Shaky", "Sheepish",
	"Sketchy", "Sleepy", "Slippery", "Smug", "Sneaky", "Soggy",
	"Spicy", "Spooky", "Squishy", "Stubborn", "Suspicious", "Tactical",
	"Tipsy", "Toasty", "Trembling", "Turbo", "Unhinged", "Unruly",
	"Unstable", "Vague", "Velvet", "Wacky", "Wholesome", "Wiggly",
	"Wobbly", "Zesty",
}

var shareNouns = []string{
	"Alpaca", "Anchovy", "Armadillo", "Avocado", "Badger", "Bagel",
	"Banana", "Biscuit", "Blobfish", "Bologna", "Broccoli", "Burrito",
	"Cabbage", "Cactus", "Capybara", "Catfish", "Cheesecake", "Chicken",
	"Chinchilla", "Churro", "Clam", "Coconut", "Cornbread", "Crab",
	"Croissant", "Crouton", "Cupcake", "Dingo", "Donut", "Duckling",
	"Dumpling", "Eel", "Eggplant", "Emu", "Ferret", "Flamingo",
	"Frog", "Gargoyle", "Gecko", "Gherkin", "Gnome", "Goblin",
	"Goose", "Gremlin", "Hamster", "Hedgehog", "Hippo", "Hotdog",
	"Iguana", "Jellybean", "Kazoo", "Kebab", "Kiwi", "Koala",
	"Kumquat", "Llama", "Lobster", "Macaroni", "Manatee", "Meatball",
	"Meerkat", "Moose", "Muffin", "Mushroom", "Nacho", "Narwhal",
	"Noodle", "Nugget", "Octopus", "Omelette", "Opossum", "Otter",
	"Pancake", "Panda", "Parrot", "Pastrami", "Peanut", "Pelican",
	"Penguin", "Pickle", "Pigeon", "Pineapple", "Platypus", "Pomegranate",
	"Potato", "Prawn", "Pretzel", "Pudding", "Puffin", "Pumpkin",
	"Quokka", "Raccoon", "Radish", "Ravioli", "Rutabaga", "Salami",
	"Sardine", "Sasquatch", "Sausage", "Scone", "Shrimp", "Sloth",
	"Snail", "Spatula", "Squid", "Squirrel", "Taco", "Toaster",
	"Tofu", "Tomato", "Tortilla", "Tuba", "Turnip", "Turtle",
	"Waffle", "Walrus", "Weasel", "Wombat", "Yak", "Zucchini",
}

func randIndex(n int) (int, error) {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0, err
	}
	return int(v.Int64()), nil
}

// generateShareToken returns a Reddit-style funny username slug (e.g. "Soggy-Waffle-4829").
func generateShareToken() (string, error) {
	ai, err := randIndex(len(shareAdjectives))
	if err != nil {
		return "", err
	}
	ni, err := randIndex(len(shareNouns))
	if err != nil {
		return "", err
	}
	num, err := randIndex(9000)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%s-%04d", shareAdjectives[ai], shareNouns[ni], 1000+num), nil
}

func hashShareToken(raw string) string {
	sum := sha256.Sum256([]byte("stash-share:" + raw))
	return hex.EncodeToString(sum[:])
}

// CreateShare mints a scoped capability share link for itemID with TTL and max view limit.
func (s *Store) CreateShare(itemID int64, ttl time.Duration, maxViews int) (string, *Share, error) {
	it, err := s.Get(itemID)
	if err != nil {
		return "", nil, err
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	now := time.Now()
	exp := now.Add(ttl)
	if !it.ExpiresAt.IsZero() && it.ExpiresAt.Before(exp) {
		exp = it.ExpiresAt
	}
	if it.BurnAfterRead && (maxViews == 0 || maxViews > 1) {
		maxViews = 1
	}
	if maxViews < 0 {
		maxViews = 0
	}

	var tok string
	var res sql.Result
	for range 10 {
		tok, err = generateShareToken()
		if err != nil {
			return "", nil, err
		}
		th := hashShareToken(tok)
		res, err = s.db.Exec(`INSERT INTO shares(token_hash, item_id, expires_at, max_views, views, created_at) VALUES(?,?,?,?,0,?)`,
			th, it.ID, exp.Unix(), maxViews, now.Unix())
		if err == nil {
			break
		}
		if !strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return "", nil, err
		}
	}
	if err != nil {
		return "", nil, err
	}
	sid, _ := res.LastInsertId()
	title := it.Title
	if title == "" {
		title = it.Filename
	}
	return tok, &Share{
		ID:        sid,
		ItemID:    it.ID,
		ItemTitle: title,
		ItemType:  it.Type,
		ExpiresAt: exp,
		MaxViews:  maxViews,
		Views:     0,
		CreatedAt: now,
	}, nil
}

// InspectShare checks a share token without incrementing view counters (safe against link-preview bots).
func (s *Store) InspectShare(rawToken string) (*Share, *Item, error) {
	_, _ = s.PurgeExpired()
	th := hashShareToken(rawToken)
	var sh Share
	var expTS, createdTS int64
	err := s.db.QueryRow(`SELECT id, item_id, expires_at, max_views, views, created_at FROM shares WHERE token_hash=?`, th).
		Scan(&sh.ID, &sh.ItemID, &expTS, &sh.MaxViews, &sh.Views, &createdTS)
	if err != nil {
		return nil, nil, err
	}
	sh.ExpiresAt = time.Unix(expTS, 0)
	sh.CreatedAt = time.Unix(createdTS, 0)
	if time.Now().After(sh.ExpiresAt) || (sh.MaxViews > 0 && sh.Views >= sh.MaxViews) {
		_, _ = s.db.Exec(`DELETE FROM shares WHERE id=?`, sh.ID)
		return nil, nil, sql.ErrNoRows
	}
	it, err := s.Get(sh.ItemID)
	if err != nil {
		_, _ = s.db.Exec(`DELETE FROM shares WHERE id=?`, sh.ID)
		return nil, nil, err
	}
	sh.ItemTitle = it.Title
	if sh.ItemTitle == "" {
		sh.ItemTitle = it.Filename
	}
	sh.ItemType = it.Type
	return &sh, it, nil
}

// ConsumeShare atomically increments the share view count and removes the share if max_views is reached.
func (s *Store) ConsumeShare(rawToken string) (*Share, *Item, error) {
	sh, it, err := s.InspectShare(rawToken)
	if err != nil {
		return nil, nil, err
	}
	res, err := s.db.Exec(`UPDATE shares SET views = views + 1 WHERE id=? AND (max_views = 0 OR views < max_views)`, sh.ID)
	if err != nil {
		return nil, nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, nil, sql.ErrNoRows
	}
	sh.Views++
	if sh.MaxViews > 0 && sh.Views >= sh.MaxViews {
		_, _ = s.db.Exec(`DELETE FROM shares WHERE id=?`, sh.ID)
	}
	return sh, it, nil
}

// ListShares returns all active share links ordered newest-first.
func (s *Store) ListShares() ([]Share, error) {
	_, _ = s.PurgeExpired()
	rows, err := s.db.Query(`SELECT sh.id, sh.item_id, it.title, it.filename, it.type, sh.expires_at, sh.max_views, sh.views, sh.created_at
		FROM shares sh JOIN items it ON it.id = sh.item_id ORDER BY sh.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Share
	for rows.Next() {
		var sh Share
		var title, fname string
		var expTS, createdTS int64
		if err := rows.Scan(&sh.ID, &sh.ItemID, &title, &fname, &sh.ItemType, &expTS, &sh.MaxViews, &sh.Views, &createdTS); err != nil {
			return nil, err
		}
		if title != "" {
			sh.ItemTitle = title
		} else if fname != "" {
			sh.ItemTitle = fname
		} else {
			sh.ItemTitle = "Untitled"
		}
		sh.ExpiresAt = time.Unix(expTS, 0)
		sh.CreatedAt = time.Unix(createdTS, 0)
		out = append(out, sh)
	}
	return out, rows.Err()
}

// RevokeShare deletes an active share link by ID.
func (s *Store) RevokeShare(id int64) error {
	_, err := s.db.Exec(`DELETE FROM shares WHERE id=?`, id)
	return err
}
