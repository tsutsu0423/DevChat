package main

// reactions.go：メッセージへのリアクション（👍 など）。
//
// ブラウザは WebSocket で {type:"react", id, emoji} を送る。まだ付けていなければ付け、付けていれば外す。
// 変わったら、そのメッセージの今のリアクションをまとめて全員に送る（type:"reactions"）。
// 「1つ増えた」「1つ減った」という差分ではなく全体を送るので、ブラウザは受け取ったものに置き換えるだけでよく、数がずれない

import (
	"encoding/json"
	"log"
	"time"

	"gorm.io/gorm/clause"
)

// reactionMinInterval: 1接続からのリアクションを受け付ける最短間隔（連打で DB への書き込みと全員への配信が続かないように）
const reactionMinInterval = 300 * time.Millisecond

// reactionEmojis は付けられる絵文字（この順番で並べて表示する。chat.html の REACTION_EMOJIS と同じにする）。
// ここにないものは受け付けない。自由に送れると、長い文などを「絵文字」として保存できてしまう
var reactionEmojis = []string{"👍", "❤️", "😂", "🎉", "👀", "✅"}

// MessageReaction は「誰がどのメッセージに、どの絵文字を付けたか」（1行 = 1人の1つ分）。
// 同じ人が同じ絵文字を2回付けられないよう、3つの組み合わせを一意にする。
// DeletedAt を持たせないのは、外したら本当に消して、もう一度付けたときに一意の制約にぶつからないようにするため
type MessageReaction struct {
	ID        uint   `gorm:"primaryKey"`
	MessageID uint   `gorm:"uniqueIndex:idx_message_reactions_one;not null"`
	UserID    uint   `gorm:"uniqueIndex:idx_message_reactions_one;not null"`
	Emoji     string `gorm:"uniqueIndex:idx_message_reactions_one;not null"`
	RoomID    uint   `gorm:"index;not null"` // 部屋を削除したとき、まとめて消すため
	CreatedAt time.Time
}

// ReactionView は、1つの絵文字と、それを付けた人の一覧（ブラウザに送る形）
type ReactionView struct {
	Emoji string         `json:"emoji"`
	Users []ReactionUser `json:"users"`
}

// ReactionUser は、リアクションを付けた人
type ReactionUser struct {
	ID       uint   `json:"id"`
	Username string `json:"username"`
}

// ReactReq は「このメッセージにこの絵文字を付けたい（付いていれば外したい）」という依頼
type ReactReq struct {
	MsgID  uint
	UserID uint
	Emoji  string
}

// validReaction は、付けられる絵文字かどうかを返す
func validReaction(emoji string) bool {
	for _, e := range reactionEmojis {
		if e == emoji {
			return true
		}
	}
	return false
}

// loadReactions は、複数のメッセージのリアクションを1回の問い合わせで読む（メッセージ ID → リアクションの一覧）。
// 履歴の50件それぞれで問い合わせると50回になって遅いので、まとめて読んでから分ける
func loadReactions(msgIDs []uint) map[uint][]ReactionView {
	result := make(map[uint][]ReactionView)
	if len(msgIDs) == 0 {
		return result
	}
	var rows []struct {
		MessageID uint
		Emoji     string
		UserID    uint
		Username  string
	}
	if err := db.Model(&MessageReaction{}).
		Select("message_reactions.message_id, message_reactions.emoji, message_reactions.user_id, users.username").
		Joins("JOIN users ON users.id = message_reactions.user_id").
		Where("message_reactions.message_id IN ?", msgIDs).
		Order("message_reactions.id").Scan(&rows).Error; err != nil {
		log.Printf("リアクションを読めませんでした: %v", err)
		return result
	}

	// 絵文字ごとに付けた人を集める（付けた順）
	users := make(map[uint]map[string][]ReactionUser)
	for _, r := range rows {
		if users[r.MessageID] == nil {
			users[r.MessageID] = make(map[string][]ReactionUser)
		}
		users[r.MessageID][r.Emoji] = append(users[r.MessageID][r.Emoji], ReactionUser{ID: r.UserID, Username: r.Username})
	}
	// 並びは reactionEmojis の順にする（Go の map は取り出す順番が毎回変わるので、そのままだと並びが入れ替わる）
	for id, byEmoji := range users {
		for _, e := range reactionEmojis {
			if len(byEmoji[e]) > 0 {
				result[id] = append(result[id], ReactionView{Emoji: e, Users: byEmoji[e]})
			}
		}
	}
	return result
}

// attachReactions は、履歴のメッセージにリアクションを付ける
func attachReactions(msgs []WSMessage) {
	ids := make([]uint, len(msgs))
	for i, m := range msgs {
		ids[i] = m.ID
	}
	reactions := loadReactions(ids)
	for i := range msgs {
		msgs[i].Reactions = reactions[msgs[i].ID]
	}
}

// handleReact は、リアクションを付けるか外して、今の一覧を全員に送る（Hub の goroutine で動く）
func (h *Hub) handleReact(req ReactReq) {
	// この部屋の、削除されていないメッセージか確かめる（ほかの部屋のメッセージの ID でも送れてしまうため）。
	// お知らせ（system）には付けられない
	var count int64
	db.Model(&ChatMessage{}).Where("id = ? AND room_id = ? AND kind <> ?", req.MsgID, h.id, "system").Count(&count)
	if count == 0 {
		return
	}

	// まず外してみて、1件も消えなければ、まだ付いていなかったということなので付ける
	res := db.Where("message_id = ? AND user_id = ? AND emoji = ?", req.MsgID, req.UserID, req.Emoji).Delete(&MessageReaction{})
	if res.Error == nil && res.RowsAffected == 0 {
		res = db.Clauses(clause.OnConflict{DoNothing: true}).
			Create(&MessageReaction{MessageID: req.MsgID, UserID: req.UserID, Emoji: req.Emoji, RoomID: h.id})
	}
	if res.Error != nil {
		log.Printf("リアクションを保存できませんでした: %v", res.Error)
		return
	}

	msg, _ := json.Marshal(WSMessage{Type: "reactions", ID: req.MsgID, Reactions: loadReactions([]uint{req.MsgID})[req.MsgID]})
	h.send(msg)
}
