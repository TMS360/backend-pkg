package tests

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/TMS360/backend-pkg/mail"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordingMailTM struct {
	calls int
}

func (r *recordingMailTM) Publish(_ context.Context, _, _ string, _ uuid.UUID, _ interface{}, _ ...interface{}) error {
	r.calls++
	return nil
}

func baseMailMessage(attachments ...mail.Attachment) mail.Message {
	cid := uuid.New()
	return mail.Message{
		CompanyID:   &cid,
		To:          []mail.Address{{Email: "broker@example.com"}},
		Subject:     "Carrier Packet",
		HTML:        "<p>Please find our carrier packet attached.</p>",
		Attachments: attachments,
	}
}

func TestMail_MaxInlineAttachmentBytes_FitsUnderKafkaLimitAfterBase64(t *testing.T) {
	assert.Equal(t, 700<<10, mail.MaxInlineAttachmentBytes)

	msg := baseMailMessage(mail.Attachment{
		Content:  make([]byte, mail.MaxInlineAttachmentBytes),
		Filename: "carrier-packet.pdf",
		MIMEType: "application/pdf",
	})
	raw, err := json.Marshal(msg)
	require.NoError(t, err)
	assert.Less(t, len(raw), 1_000_000, "JSON payload with max inline attachment must stay under 1 MB Kafka message limit")
}

func TestMail_Send_InlineAttachmentLimit(t *testing.T) {
	t.Run("accepts 700 KiB inline attachment", func(t *testing.T) {
		tm := &recordingMailTM{}
		pub := mail.NewPublisher(tm)

		id, err := pub.Send(context.Background(), baseMailMessage(mail.Attachment{
			Content:  make([]byte, 700<<10),
			Filename: "carrier-packet.pdf",
			MIMEType: "application/pdf",
		}))
		require.NoError(t, err)
		assert.NotEqual(t, uuid.Nil, id)
		assert.Equal(t, 1, tm.calls)
	})

	for _, tc := range []struct {
		name string
		size int
	}{
		{name: "rejects 700 KiB + 1 byte", size: (700 << 10) + 1},
		{name: "rejects 780 KiB (old Kafka-overflow gap)", size: 780 << 10},
		{name: "rejects 900 KiB (old Kafka-overflow gap)", size: 900 << 10},
		{name: "rejects 1 MiB", size: 1 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tm := &recordingMailTM{}
			pub := mail.NewPublisher(tm)

			id, err := pub.Send(context.Background(), baseMailMessage(mail.Attachment{
				Content:  make([]byte, tc.size),
				Filename: "carrier-packet.pdf",
				MIMEType: "application/pdf",
			}))
			require.Error(t, err)
			assert.Equal(t, uuid.Nil, id)
			assert.Equal(t, 0, tm.calls, "must not publish oversized inline attachment")
		})
	}

	t.Run("rejects multiple inline attachments exceeding total limit", func(t *testing.T) {
		tm := &recordingMailTM{}
		pub := mail.NewPublisher(tm)

		id, err := pub.Send(context.Background(), baseMailMessage(
			mail.Attachment{Content: make([]byte, 400<<10), Filename: "part1.pdf", MIMEType: "application/pdf"},
			mail.Attachment{Content: make([]byte, 400<<10), Filename: "part2.pdf", MIMEType: "application/pdf"},
		))
		require.Error(t, err)
		assert.Equal(t, uuid.Nil, id)
		assert.Equal(t, 0, tm.calls)
	})

	t.Run("accepts FileID attachment", func(t *testing.T) {
		tm := &recordingMailTM{}
		pub := mail.NewPublisher(tm)
		fid := uuid.New()

		id, err := pub.Send(context.Background(), baseMailMessage(mail.Attachment{
			FileID:   &fid,
			Filename: "carrier-packet.pdf",
			MIMEType: "application/pdf",
		}))
		require.NoError(t, err)
		assert.NotEqual(t, uuid.Nil, id)
		assert.Equal(t, 1, tm.calls)
	})
}
