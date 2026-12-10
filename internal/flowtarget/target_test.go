package flowtarget

import "testing"

func TestCut(t *testing.T) {
	cases := []struct {
		text string
		name string
		rest string
		ok   bool
	}{
		{text: "@review why did it stop", name: "review", rest: "why did it stop", ok: true},
		{text: "@review", name: "review", rest: "", ok: true},
		{text: "@review\ncheck the log", name: "review", rest: "\ncheck the log", ok: true},
		{text: "  @meta\n\ttrailing", name: "meta", rest: "\n\ttrailing", ok: true},
		{text: "@a_b-c.d x", name: "a_b-c.d", rest: "x", ok: true},
		// Not a target: prose that merely starts with the character.
		{text: "@ review", ok: false},
		{text: "@", ok: false},
		{text: "@review)", ok: false},
		{text: "@review, please look", ok: false},
		{text: "what about @review", ok: false},
		{text: "＠review full width", ok: false},
		{text: "mail me at foo@example.com", ok: false},
		{text: "", ok: false},
	}
	for _, test := range cases {
		name, rest, ok := Cut(test.text)
		if ok != test.ok || name != test.name || rest != test.rest {
			t.Errorf("Cut(%q) = (%q, %q, %v), want (%q, %q, %v)",
				test.text, name, rest, ok, test.name, test.rest, test.ok)
		}
	}
}

func TestStripIsIdempotent(t *testing.T) {
	once := Strip("@meta look at turn 3")
	if once != "look at turn 3" {
		t.Fatalf("Strip removed the wrong span: %q", once)
	}
	if again := Strip(once); again != once {
		t.Fatalf("Strip is not idempotent: %q then %q", once, again)
	}
	if plain := Strip("nothing to strip"); plain != "nothing to strip" {
		t.Fatalf("Strip changed text with no target: %q", plain)
	}
}
