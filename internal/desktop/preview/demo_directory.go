package preview

import (
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	cv "github.com/ai-poet/cheaprouter-harness/internal/desktop/conversation"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func (b *demo) fieldGuide() viewmodel.DirectoryContact {
	return viewmodel.DirectoryContact{
		Node: b.host, Kind: protocol.DirectoryBot, ID: "field-guide",
		Name: b.t("garden.bot.guide"), Avatar: "ow-bear-red-panda",
	}
}

// NewDemoBotDraft builds an unsent conversation for the contact's welcome page.
func NewDemoBotDraft(contact viewmodel.DirectoryContact, id string) *Conversation {
	return &Conversation{
		Node: contact.Node, ID: id, Title: contact.Name, Updated: Now,
		Directory: &contact, FreshDirectory: true,
		Bot: &cv.Bot{ID: contact.ID, Name: contact.Name, Avatar: contact.Avatar},
	}
}

func (b *demo) gardenChecklist(guide viewmodel.DirectoryContact) *Conversation {
	const id = "chat/garden-checklist"
	turn := b.user(id+"/0", "garden_checklist.user")
	turn.Controls = cv.Controls{NoWorktree: true}
	turn.Reply = done(cv.Completed, 11)
	turn.Reply.Speaker = cv.Speaker{Kind: guide.Kind, ID: guide.ID, Name: guide.Name, Portrait: guide.Avatar}
	turn.Reply.Blocks = []cv.Block{text(b.t("garden_checklist.answer"))}
	c := b.conv(id, "garden_checklist.title", Idle, 31*time.Minute, cv.Usage{Tokens: 1200, Speed: 76, Cost: 0.0007, Context: 0.01}, turn)
	c.Node, c.Directory = guide.Node, &guide
	c.Bot = &cv.Bot{ID: guide.ID, Name: guide.Name, Avatar: guide.Avatar}
	return c
}

func (b *demo) gardenKickoff(guide viewmodel.DirectoryContact) *Conversation {
	const id = "chat/garden-kickoff"
	fieldGuide := cv.Speaker{Kind: guide.Kind, ID: guide.ID, Name: guide.Name, Portrait: guide.Avatar}
	roster := cv.Speaker{Kind: "bot", ID: "roster-keeper", Name: b.t("garden.bot.roster"), Portrait: "ow-fox-orange"}
	calendar := cv.Speaker{Kind: "system", ID: "module:calendar", Name: b.t("garden.calendar")}

	plan := b.user(id+"/0", "garden.0.user")
	plan.Controls = cv.Controls{NoWorktree: true}
	plan.Reply = done(cv.Completed, 36)
	plan.Reply.Speaker = fieldGuide
	plan.Reply.Blocks = []cv.Block{text(b.t("garden.0.plan")), text(b.t("garden.0.revised"))}

	rosterCheck := b.user(id+"/1", "garden.1.input")
	rosterCheck.InputSpeaker = fieldGuide
	rosterCheck.Controls = cv.Controls{NoWorktree: true}
	rosterCheck.Reply = cv.Reply{Speaker: roster, Status: cv.Running, Phase: cv.Generating, Elapsed: secs(12)}
	rosterCheck.Reply.Blocks = []cv.Block{text(b.t("garden.1.reply"))}

	c := b.conv(id, "garden.title", Running, 4*time.Minute, cv.Usage{Tokens: 4800, Speed: 77.8, Cost: 0.0029, Cached: 2600, Context: 0.02}, plan, rosterCheck)
	// A calendar update arrives between the initial plan and its revision.
	first := &c.Turns[0]
	update := b.t("garden.0.update")
	first.Segments = []cv.Segment{
		{Inputs: []cv.Input{{ID: first.ID, User: first.User, Speaker: cv.Speaker{Kind: "user", ID: "owner"}, Sent: first.Sent}}},
		{From: 1, Inputs: []cv.Input{{ID: first.ID + "/calendar", User: update, Speaker: calendar, Sent: first.Sent.Add(20 * time.Second)}}},
	}
	first.User += "\n\n" + update
	c.Queue = []composer.Queued{
		{ID: id + "/queue-weather", Text: b.t("garden.queue.weather"), NoEdit: true},
		{ID: id + "/queue-owner", Text: b.t("garden.queue.owner")},
	}
	return c
}

const gardenReviewID = "chat/garden-announcement-review"

func (b *demo) gardenReview() *Conversation {
	turn := b.user(gardenReviewID+"/0", "garden_review.user")
	turn.Controls = cv.Controls{NoEdit: true, NoFork: true, NoRewind: true, NoWorktree: true}
	turn.Reply = cv.Reply{Status: cv.Running, Phase: cv.AwaitingResponse, Elapsed: secs(26)}
	askID, prompt := turn.ID+"/ask", b.t("garden_review.prompt")
	turn.Reply.Blocks = []cv.Block{
		text(b.t("garden_review.plan")),
		question(askID, cv.QuestionPending, prompt, nil),
	}
	c := b.conv(gardenReviewID, "garden_review.title", Waiting, 11*time.Minute, cv.Usage{Tokens: 1600, Speed: 79.4, Cost: 0.0010, Context: 0.01}, turn)
	c.Node, c.OwnerReview = b.host, true
	c.Waiting.Question = &composer.Ask{ID: askID, Kind: composer.AskPlan, Prompt: prompt}
	return c
}
