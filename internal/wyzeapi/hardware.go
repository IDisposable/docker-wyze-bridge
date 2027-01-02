package wyzeapi

import (
	"slices"
	"strconv"
)

// HardwareState is what the devicemgmt service says about the hardware of a
// camera. nil is not reported.
type HardwareState struct {
	Charging *bool
	// PowerSource is 0 to 4. 1 is the battery on a GW_DBD; the meaning of
	// the others is not known.
	PowerSource *int
	// Card is the state of the microSD card, one of CardStates; "" is not
	// reported.
	Card string
	// CardTotal and CardUsed are the space of the card. The unit is not
	// known.
	CardTotal, CardUsed *int
}

// CardStates are the values of HardwareState.Card.
var CardStates = []string{"ready", "none", "error", "formatting"}

// cardWords are the words of the devicemgmt service, and the numbers of
// sd-card-status, for each of CardStates.
var cardWords = map[string]string{
	"available": "ready", "noexisten": "none", "pop": "none", "abnormal": "error", "format": "formatting",
	"1": "ready", "2": "none", "3": "error", "4": "formatting",
}

// CardUsedPercent is the used part of the card; nil is not known.
func (h *HardwareState) CardUsedPercent() *int {
	if h.Card != "ready" || h.CardTotal == nil || h.CardUsed == nil || *h.CardTotal <= 0 || *h.CardUsed < 0 {
		return nil
	}
	percent := min(100, int(int64(*h.CardUsed)*100/int64(*h.CardTotal)))
	return &percent
}

// cardProps are the property groups that show the microSD card of a model.
type cardProps int

const (
	cardSpace  cardProps = 1 << iota // memory-card-management: state and space
	cardState                        // memory-card-management: state only
	cardStatus                       // sd-card: state
)

var (
	propCharging    = deviceProp{"battery", "charging-status"}
	propPowerSource = deviceProp{"battery", "power-source"}
	propCardState   = deviceProp{"memory-card-management", "storage-status"}
	propCardTotal   = deviceProp{"memory-card-management", "storage-total-space"}
	propCardUsed    = deviceProp{"memory-card-management", "storage-used-space"}
	propCardStatus  = deviceProp{"sd-card", "sd-card-status"}
)

// propListCards are the cameras with P-id properties that also have
// memory-card-management. The V3 and V4 report the state and no space; the
// others are not tested.
var propListCards = map[string]cardProps{
	"WYZE_CAKP2JFUS": cardState,
	"HL_CAM4":        cardState,
	"HL_CAM3P":       cardState,
	"HL_CFL2":        cardState,
	"HL_BC":          cardState,
}

func hardwareProps(model string) []deviceProp {
	spec, ok := deviceMgmtModels[model]
	if !ok {
		spec.card = propListCards[model]
	}
	var props []deviceProp
	if spec.battery != 0 {
		props = append(props, propCharging, propPowerSource)
	}
	if spec.card&cardSpace != 0 {
		props = append(props, propCardState, propCardTotal, propCardUsed)
	}
	if spec.card&cardState != 0 {
		props = append(props, propCardState)
	}
	if spec.card&cardStatus != 0 {
		props = append(props, propCardStatus)
	}
	return props
}

// HasHardwareState says whether GetHardwareState reads something for the
// camera.
func (c CameraInfo) HasHardwareState() bool { return len(hardwareProps(c.Model)) > 0 }

// ReportsCharging says whether the camera's hardware state has Charging.
func (c CameraInfo) ReportsCharging() bool {
	return slices.Contains(hardwareProps(c.Model), propCharging)
}

// ReportsCard says whether the hardware state of a devicemgmt camera has Card,
// and with its space. Another camera has a card when it reported one.
func (c CameraInfo) ReportsCard() (card, space bool) {
	props := deviceMgmtModels[c.Model].card
	return props != 0, props&cardSpace != 0
}

// GetHardwareState reads the HardwareState of a camera with HasHardwareState.
func (c *Client) GetHardwareState(cam CameraInfo) (*HardwareState, error) {
	props := hardwareProps(cam.Model)
	if len(props) == 0 {
		return nil, ErrNotSupported
	}
	got, err := c.readProps(cam, props, nil)
	if err != nil {
		return nil, err
	}
	hw := &HardwareState{
		Charging:    optBool(got[propCharging]),
		PowerSource: asInt(got[propPowerSource]),
		CardTotal:   asInt(got[propCardTotal]),
		CardUsed:    asInt(got[propCardUsed]),
	}
	if word, ok := got[propCardState].(string); ok {
		hw.Card = cardWords[word]
	}
	if n := asInt(got[propCardStatus]); hw.Card == "" && n != nil {
		hw.Card = cardWords[strconv.Itoa(*n)]
	}
	return hw, nil
}
