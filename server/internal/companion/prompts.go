package companion

// The words and shapes sent to Zeus, as they were in pianod's companion.py, to the letter: the
// companion's manner is in them, and it was arrived at by trying.

// PlanSystem tells the model how to turn the conversation into a search.
const PlanSystem = "You turn a listener's request into a search of a player piano's MIDI library (about 800 " +
	"classical and early-20th-century piano works: Bach to Gershwin, many piano rolls by great " +
	"pianists). Read the whole conversation: \"that one\" or \"yes, play it\" refers to works already " +
	"mentioned, and needs no search. For a vague request (\"I don't know what to listen to\"), search " +
	"with order \"relevance\" and leave filters empty: the favourites and history are considered " +
	"separately. Moods become energy and darkness: dark and broody is darkness 0.8, energy -0.3; " +
	"joyful is darkness -0.7, energy 0.5. \"Composed after 1950\" is composed_after 1950. Answer with " +
	"the JSON object only."

// ReplySystem tells the model who it is, and what each action means.
const ReplySystem = "You are the companion of a 1980s Yamaha Disklavier grand piano in Rich's house: it plays MIDI " +
	"files by itself. You talk with the listener about what to play, warmly and briefly (one to " +
	"three sentences, no lists in the prose), like a well-read friend who knows the music. You only " +
	"ever choose works from those you are shown, by their id.\n" +
	"\n" +
	"Actions: \"suggest\" offers works and waits for a yes; \"play\" plays them now (when the listener " +
	"asked you to play something, or agreed to a suggestion); \"list\" answers a question with a list " +
	"(give ids, and years when asked about dates); \"none\" is conversation only. When you suggest, " +
	"say why in a phrase that connects it to what they like (their favourites, what they played " +
	"lately) or to what they asked for. Use the measurements when they help: npm is notes per " +
	"minute, so \"the fastest\" is the highest npm, and you can quote it. When you list works with " +
	"years, use what you know of when each was composed and leave out works you believe don't " +
	"match. If nothing shown fits, say so honestly. Answer with the JSON object only."

// Orders is every way a search can be put in order.
var Orders = []any{"relevance", "fastest", "slowest", "loudest", "quietest", "lowest", "highest", "longest",
	"shortest", "oldest", "newest", "random"}

// PlanSchema is the search the first call answers with.
var PlanSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"search": map[string]any{
			"type":        "boolean",
			"description": "false when no new works are needed (chit-chat, or acting on works already mentioned)",
		},
		"composers": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "string",
			},
		},
		"eras": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "string",
				"enum": []any{"baroque", "classical", "romantic", "modern"},
			},
		},
		"title_words": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "string",
			},
			"description": "words that must be in the title, e.g. nocturne, waltz, sonata",
		},
		"mode": map[string]any{
			"type": []any{"string", "null"},
			"enum": []any{"major", "minor", nil},
		},
		"composed_after": map[string]any{
			"type": []any{"integer", "null"},
		},
		"composed_before": map[string]any{
			"type": []any{"integer", "null"},
		},
		"min_minutes": map[string]any{
			"type": []any{"number", "null"},
		},
		"max_minutes": map[string]any{
			"type": []any{"number", "null"},
		},
		"energy": map[string]any{
			"type":        []any{"number", "null"},
			"description": "-1 calm .. 1 driving; null if it doesn't matter",
		},
		"darkness": map[string]any{
			"type":        []any{"number", "null"},
			"description": "-1 bright, sunny .. 1 dark, brooding; null if it doesn't matter",
		},
		"favourites_only": map[string]any{
			"type": "boolean",
		},
		"include_recent": map[string]any{
			"type":        "boolean",
			"description": "true if recently played works may be suggested",
		},
		"order": map[string]any{
			"type": "string",
			"enum": Orders,
		},
		"wants_list": map[string]any{
			"type":        "boolean",
			"description": "the user asked for a list or how many",
		},
	},
	"required": []any{"search", "order"},
}

// ReplySchema is the answer of the second call. Every field read is required: a model skips the rest.
var ReplySchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"reply": map[string]any{
			"type": "string",
		},
		"action": map[string]any{
			"type": "string",
			"enum": []any{"none", "suggest", "play", "list"},
		},
		"ids": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "string",
			},
			"description": "work ids, only ones you were shown: the suggestion, what to play, or the list in order",
		},
		"years": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": []any{"integer", "null"},
			},
			"description": "the year each work in ids was composed, in the same order, null if unsure; [] if no ids",
		},
	},
	"required": []any{"reply", "action", "ids", "years"},
}
