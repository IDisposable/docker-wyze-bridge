package wyzeapi

import (
	"slices"
)

// quickReplies are what a doorbell can say by itself, in the order of its
// numbers.
var quickReplies = []string{"help", "coming", "package", "recorded", "tone"}

// QuickReplies lists the replies that the camera has. A doorbell on Gwell
// takes the index in the list; the Wyze cloud counts from 1.
func (c CameraInfo) QuickReplies() []string {
	spec := ModelSpecFor(c.Model)
	if !c.firmwareFrom(spec.QuickRepliesFrom) {
		return nil
	}
	return quickReplies[:spec.QuickReplies]
}

// repliesByAction says whether run_action takes the quick reply.
func (c CameraInfo) repliesByAction() bool {
	return c.IsTutkStreamer() && len(c.QuickReplies()) > 0
}

func (c *Client) quickReply(cam CameraInfo, reply string) error {
	i := slices.Index(cam.QuickReplies(), reply)
	if i < 0 {
		return errBadSetting("quick_reply", reply)
	}
	return c.runAction(cam, "quick_response_message", map[string]any{"message_id": i + 1})
}
