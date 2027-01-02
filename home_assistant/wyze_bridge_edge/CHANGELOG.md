# Changelog

## 5.15.0-edge

Edge builds are numbered `5.15.0-edgeYYYYMMDDHHMM`.

**Before you update**

- **Home Assistant 2024.11** or newer is necessary.
- **MQTT values changed** to `on` and `off` on these state topics: `irled`,
	`status_light`, `motion_detection`, `motion_tagging`, `notifications`,
	`hor_flip`, `ver_flip`, `audio`, `recording` and `stream_ok`. Home Assistant
	entities need no change. An automation or a program that reads the topics
	does. The commands also take the old values. The
	[migration guide](https://github.com/IDisposable/docker-wyze-bridge/blob/dev/MIGRATION.md#changed-mqtt-values-and-discovery-5150)
	has the list, and the steps to go back to 5.14.

**New**

- **MQTT for other programs**: `<cam>/capabilities` lists the controls of a
	camera with their values and topics, and
	[asyncapi.yaml](https://github.com/IDisposable/docker-wyze-bridge/blob/dev/DOCS/asyncapi.yaml)
	describes all topics in the AsyncAPI format.
- **Battery Cam Pro** (`AN_RSCW`) streams over WebRTC. The bridge wakes the
	camera when a viewer connects, but not while it is turned off. Not tested on a
	camera yet.
- **Events in MQTT and webhooks.** Each camera has sensors for motion, sound,
	smoke alarm, CO alarm, person, pet, vehicle and package, and an event entity.
	A doorbell also has a doorbell sensor and a **Ring** event. A sensor is on for
	30 seconds. The webhook event is `camera_event`. The events come from the Wyze
	cloud. Person, pet, vehicle and package can need a Wyze plan.
- **microSD card** in Home Assistant, MQTT and on the camera page for the V3, V4
	and other cameras with a direct local connection (TUTK): the state and the used
	space. The size is in MQTT only (`sd_card_total`). The camera reports the space
	when a stream starts, so the value can be old. A camera that reports no card
	data gets no new sensor. Tested on a V3 and a V4.
- **Spotlight brightness** on the Floodlight Pro, and on a V3 with the Floodlight
	accessory. Tested on the V3, not on a Floodlight Pro yet.
- **House chime** on the Battery Video Doorbell: none, digital or mechanical, and
	how long a digital one sounds. Not tested on a camera yet.
- **Power saving** on the Battery Cam Pro, Battery Cam Solar and Video Doorbell
	Duo. Not tested on a camera yet.
- `is_doorbell` in **Model Overrides**, for a doorbell that the bridge does not
	know.

**Changes**

- **Home Assistant entities** come in one message for each device. The entities
	move at the first start, and keep their IDs, history and your changes. Their
	names no longer contain the camera name, and the settings and health values are
	in the **Configuration** and **Diagnostic** parts of the device page. For a new
	camera, Bitrate, FPS, Take Photo, Wi-Fi Signal and RSSI are off until you turn
	them on.
- The bridge sends the entities and states again when Home Assistant starts. The
	entities show as unavailable when the bridge stops.
- **Alerts** are polled each 5 seconds, not each minute, when **Poll Interval** is
	not set. Set a longer time for fewer calls to the Wyze cloud. A slow clip
	download does not delay the events, and after an error the bridge waits up to
	one minute.
- The smoke alarm and the CO alarm have their own names in the alerts.
- **Frozen picture with sound**: when a viewer waits for video for 20 seconds and
	only the sound goes on, go2rtc connects to the camera again. The viewers stay
	connected. This is for TUTK and RTSP cameras without a battery. The Gwell proxy
	does the same after the **Gwell Stall Timeout** (30 seconds), for all Gwell
	cameras. Before, the sound kept the old session open.
- The bridge gives go2rtc and the Gwell proxy 3 seconds to close their camera
	sessions when it stops.
- The camera page shows why a reconnect failed, not only why the first connection
	failed. For a Gwell camera it shows the reason from the Gwell proxy.
- **Gwell cameras** get a message when the last viewer leaves, so the camera can
	stop the video at once. This can help the battery of a doorbell. Not tested on a
	camera yet.

**Fixes**

- **Security**: a reverse proxy on the same host as the bridge could pass requests
	from outside to the internal addresses under `/internal/`, which need no login.
	One of them gives a Gwell access token of the Wyze account. The bridge now
	refuses these requests, and the token needs a key that changes at each start.
	Block `/internal/` in your proxy too.
- **Slow starts and stops on weak Wi-Fi** (V3, V4 and Bulb Cam): when a part of
	the video never arrived, the bridge closed the connection and started again,
	sometimes many times. It now continues with the next picture.
- **The dashboard and the camera page** waited 20 seconds or more after a failed
	start before they tried again, and **Restart Stream** was faster. The first new
	try now comes after about 3 seconds.
- **More than one Gwell camera** (OG, Doorbell Pro, Pan Duo and others): each
	camera after the first started 23 seconds later. It now starts about 2 seconds
	after the one before. Tested with an OG and a Doorbell Pro.
- **ONVIF pan and tilt** on Gwell and Lake cameras, such as the Pan v4: a
	relative move gave an error. The camera now turns one step, left and right or up
	and down, not both in one move. Not tested on a camera yet.
- **MQTT** kept the state `online` after some stops of the bridge.
- **go2rtc** has 17 more fixes from the go2rtc project and its contributors. The
	ones that you can notice: the time of a recording or stream goes on correctly
	after the camera connects again, WebRTC sound has less delay, and a failed
	WebRTC connection does not stay open. The full list with the authors is in the
	[UPSTREAM.md of the fork](https://github.com/IDisposable/go2rtc/blob/edge/UPSTREAM.md).
- **Battery Video Doorbell** (`ME_DB1`) had a picture but no sound. The bridge
	took an audio stream that the doorbell announces but does not use. It now takes
	the one with the sound. Thanks to @lemontyc, who found the cause and tested the
	change on firmware 1.0.1.2388 (#162).

## 5.14.3-edge

Edge builds are numbered `5.14.3-edgeYYYYMMDDHHMM`.

**Fixes**

- **Voice messages stopped partway** when a viewer connected or left during the
	message, for example for a snapshot. The message now plays to its end. Thanks to
	@scottdonschikowski-coder for the test and the times (#235).
- **"A message is already playing"** for about 15 seconds after the end of a voice
	message. The camera now takes the next message about 3 seconds after the end
	(#235).

The sound fix of 5.14.2 is confirmed on a Cam v2 and a Pan v1: live talk is
clear, at normal speed, and the Wyze app can talk after it.

## 5.14.2-edge

Edge builds are numbered `5.14.2-edgeYYYYMMDDHHMM`.

**Fixes**

- **Live talk and voice messages were static** on a camera whose microphone sends
	G.711, such as the Cam v2 and the Pan v1. The bridge sent the format of the
	microphone to the speaker, and the speaker takes 16-bit PCM. Not tested on
	these cameras yet. Thanks to @scottdonschikowski-coder for the report (#235).
- **Speaker busy in the Wyze app** after a talk or a voice message: the bridge
	kept the speaker until the stream stopped. It now releases it at the end
	(#235).
- **Live talk from a browser** can now reach cameras with a PCM microphone, such
	as the V3 and Pan v3. The bridge converts the sound, and refused it before.
- **Voice messages to a V4** did not start, because the bridge asked for an audio
	format that go2rtc does not know.

## 5.14.1-edge

Edge builds are numbered `5.14.1-edgeYYYYMMDDHHMM`.

**Fixes**

- **V3 and V4 on a weak Wi-Fi signal**: the bridge now asks these cameras to send
	a lost packet again, as it did for the Bulb Cam. Before, one lost packet
	removed a whole picture, and often the full picture that all others need, so
	the player stopped and connected again. In a test with 2% of the video packets
	removed, at most 1 of 10 full pictures arrived without this, and all with it.
	Thanks to @kakins for the logs (#231).
- **A camera with only failed snapshots** never changed from TUTK to WebRTC,
	because go2rtc reported a failed snapshot as a good, empty picture. The bridge
	now shows the error and counts it, and no empty snapshot file is written.
	Thanks to @jraben for the report (#144).
- **Floodlight V2**: when the search for the port of the camera finds nothing, the
	bridge changes the camera to WebRTC at once, not after 5 failures.
- **Open camera page after an audio or quality change, or Restart Stream**: the
	page connects to the new stream at once. It waited 5 to 7 seconds for the
	browser to see that the old connection was dead. Thanks to @racketier for the
	measurement (#222).
- **"Not on this LAN?"** came back when a camera with good video went idle, if the
	LAN sweeps did not hear it (on another VLAN, for example). Video now clears the
	note until the bridge restarts, and the bridge tries such a camera again after
	a failure.
- A WebRTC connection that fails while the camera connects now counts as a failed
	start, as a timeout does.

## 5.14.0-edge

Edge builds are numbered `5.14.0-edgeYYYYMMDDHHMM`.

**Changes**

- **Quick reply of a doorbell**: a press makes the doorbell say "Can I help you?",
	"Be there shortly" or "Leave package at door". It is on the **Camera** tab, in
	Home Assistant as a button for each reply, and on the MQTT topic
	`set/quick_reply`. For the Doorbell V1 and V2, the Battery Video Doorbell, the
	Video Doorbell Duo (which has two more replies), and the Doorbell Pro from
	firmware 1.0.64. The last two take it only while the stream runs. Not tested on
	a doorbell yet.
- **Ring as a chime**: the **Camera** tab and the MQTT topic `set/ring_chime` make
	a camera ring at the volume that you give, from 1 to 100. For the V3, V4, Pan
	v3, Pan v4, Bulb Cam Pan, V4 Lite, Battery Video Doorbell, Battery Cam Solar,
	and the `GW_` cameras but the Cam Pan Duo and the doorbells. Not tested yet: it
	is not known if each of them rings.
- **Warning sound at motion** on the Bulb Cam, and on the Floodlight v2 from
	firmware 4.53.6.0736: on or off, voice or tone, and the interval, as on the
	other cameras. Not tested on these two yet.
- **Audio, quality and Restart Stream reach every viewer**: a camera page that was
	already open kept the old stream, with its sound, until a reload, and so did
	RTSP clients. The bridge now disconnects them, and they connect to the new
	stream. A recorder starts a new file. Thanks to @racketier for the report
	(#222).
- **Full screen on every camera page**: the button was only on the page of the
	Doorbell Pro. The picture keeps its rotation, and one lens of a two-lens camera
	stays alone. An iPhone has no button: use the one in the video controls.
- **Camera starts**, from the log that @kakins sent (#231):
	- A WebRTC camera gets 60 seconds to connect. The limit was 20 seconds, and a
		V3 can need 40 for its first answer.
	- A TUTK camera that sends video, but no complete keyframe yet, gets 12 seconds
		and not 5.
	- The end of a TUTK session no longer takes up to 5 seconds, in which a new
		viewer had to wait. On two V3 the dial and its end now take 0.8 seconds, not
		5.7.
	- The bridge now counts a TUTK login or a WebRTC connection that timed out as a
		failed start, and starts the stream again.
	- The error of a failed start tells what was missing: no packets, no complete
		keyframe, no answer from the camera, or no media path.

## 5.13.0-edge

Edge builds are numbered `5.13.0-edgeYYYYMMDDHHMM`.

**Changes**

- **The Doorbell Pro streams over your LAN**: it now uses Gwell P2P, as the other
	`GW_` cameras do, and no longer WebRTC. The picture is the full 1440x1440;
	WebRTC cuts it to 1440x800. The sound is 16 kHz, not 8 kHz. The first picture
	takes about 7 seconds, as before, but up to about 35 seconds on the first start
	of the bridge or just after another Gwell camera connects. When Gwell fails
	again and again, the bridge moves the doorbell to WebRTC. To stay on WebRTC,
	add `GW_BE1` with `is_webrtc` on in **Model Overrides**. Tested on a doorbell
	on wires, with its chime; not tested on one that runs only on its battery.
- **Straight picture of the Doorbell Pro**: its wide lens bends the picture. The
	camera page, the dashboard and the snapshots now show it flat. The new
	**Straighten** button on the camera page turns this off and on, and **Full
	screen** shows the picture on the full screen. The flat picture loses its
	edges, and with them the date and time. The RTSP, HLS and WebRTC streams, the
	recordings and the ONVIF snapshot stay as the camera sends them.
- **HD and SD buttons**: the camera page shows them only for a camera that takes
	them. For the others they gave an error.
- **Sound of the Gwell cameras** (OG and the other `GW_` models): the stream now
	has the sound of the camera, in the WebUI, RTSP, ONVIF and recordings.
	`AUDIO_<CAM>` and the audio switch apply to these cameras too. Tested on an
	OG (AAC) and a Doorbell Pro (G.711); not tested on the other models yet. There
	is no intercom.
- **LAN address of a Gwell camera**: the bridge now also uses the address that the
	camera itself reports, so a camera that the LAN search cannot find can stream
	directly with no pinned address. An OG does not report one.
- **Video of the Gwell cameras**: each picture now has the time that the camera
	gave it, and comes out about 100 ms earlier.
- **Sound over ONVIF**
	([#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141)): the
	ONVIF server now announces the microphone of a camera that has its audio on,
	so a recorder such as UniFi Protect can ask for the sound. Not tested in
	UniFi Protect yet.
- **Lens pictures of the Video Doorbell Duo**
	([#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170)): the
	cut between the two lenses was 60 lines too high, so the doorstep picture
	started with a strip of the street. The street is now 1600x1200 and the
	doorstep 1600x1080. Not tested on a real camera yet.
- **Stop with an open player**
	([#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170)): the
	video continued on an open page or recorder, and the camera stayed awake.
	**Stop** now ends each viewer of the camera, for all cameras and protocols.
	With `GO2RTC_URL`, update your go2rtc to the latest build of our fork too.
- **Start right after the bridge starts**: a **Start** before go2rtc was up was
	lost, and the camera stayed at "connecting".
- **Reconnect of a Gwell camera with MQTT off**: the button did not end the wait
	between two connection attempts.

## 5.12.1-edge

Edge builds are numbered `5.12.1-edgeYYYYMMDDHHMM`.

**Changes**

- **"event 11" on the Alerts page**: it is a clip that a rule in the Wyze app
	started, so the page now shows **Recorded by a Wyze rule**. A doorbell ring
	shows **Doorbell**. The alerts that you already have get the new names too.
- **Late tags and clips on the Alerts page**
	([#228](https://github.com/IDisposable/docker-wyze-bridge/pull/228)): Wyze
	can add the tags and the clip of an event after the bridge has copied it. The
	bridge now asks again for each incomplete alert until 10 minutes after the
	event. `ALERTS_LOOK_BACK` (**alerts**, **Look-Back Time** in the add-on)
	changes this time, and `0` turns it off. An event that Wyze lists after a
	newer one is no longer lost.
- **Solar Cam Pan with the audio on**
	([#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141)): the
	picture froze or stayed black. The camera announces two audio streams, and
	the bridge now takes the second one, as it does for the Bulb Cam Pan.
- **Substreams in UniFi Protect**
	([#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141)): the
	picture was damaged below the top half. A transcoded substream and the stream
	of one lens now have one slice for each picture.
- **Motor speed of the Cam Pan Lite**
	([#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184)): the
	setting did nothing. It now goes to the camera over your network. Not tested
	on a real camera yet.
- **Message for a camera that does not stream**
	([#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184)): a
	command that needs the stream gave "no active TUTK session" for all cameras.
	The message now says to start the stream.

## 5.12.0-edge

Edge builds are numbered `5.12.0-edgeYYYYMMDDHHMM`.

**Changes**

- **A camera for each lens of the Video Doorbell Duo**
	([#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170)):
	`<cam>_lens1` is the street and `<cam>_lens2` the doorstep, each with its own
	tile, streams, snapshot, Home Assistant camera and ONVIF device. To turn it
	off, set **A camera for each lens** on the **Bridge** tab of the camera to
	off, or set `SPLIT_LENSES_<CAM>=false`. Not tested on a real camera yet.
- **Home Assistant settings with no stream**
	([#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170)):
	the settings of a Gwell, Lake or WebRTC camera stay available when its stream
	is stopped. The **Stream** and **Power** switches of all cameras stay
	available too, so Home Assistant can start a stopped stream.
- **Home Assistant values that stay unknown**: when you open the page of a Gwell
	camera, the bridge now also gives the values that it reads to MQTT and Home
	Assistant. `<cam>/param_info/get` does the same with no page.
- **Entities that do nothing**: a Gwell, Lake or WebRTC camera has no more Home
	Assistant entities for settings that it does not have, such as **Flip
	Horizontal**.
- **Notifications and motion detection**: the **Detection** tab now shows if they
	are on or off.
- **Pan and tilt buttons in Home Assistant**
	([#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184)):
	**Pan Left**, **Pan Right**, **Tilt Up** and **Tilt Down** turn a pan camera
	by about 15 degrees while its stream runs. In MQTT it is `set/rotary_step`
	with `left`, `right`, `up` or `down`.
- **Pan cruise of the Cam Pan Lite**
	([#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184)):
	the switch did nothing. **Pan cruise** and **Motion tracking** now go to the
	camera over your network, and the Cam Pan Duo has **Pan cruise** too. Not
	tested on a real camera yet.
- **Pan cameras that turn too far**
	([#216](https://github.com/IDisposable/docker-wyze-bridge/issues/216)):
	a stop that is lost on the network leaves the motor turning. The bridge now
	sends each stop 3 times to a Cam Pan, Pan v2, Pan v3 or Pan Pro. Not tested
	on a real camera yet.
- **Black or frozen picture when the sound does not come**
	([#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141)):
	when a camera says that it has sound but sends none, or sends it with gaps,
	the page now plays the video alone. Not tested on a real camera yet.
- **Larger dashboard tiles**
	([#80](https://github.com/IDisposable/docker-wyze-bridge/issues/80)):
	the **▦** button in the header sets small, medium or large tiles. Each browser
	keeps its own size.
- **A turned picture fills the height**
	([#80](https://github.com/IDisposable/docker-wyze-bridge/issues/80)):
	a 4:3 picture that you turn with ⟳, such as the one of the V1 doorbell, is a
	third larger in its tile and on the camera page, and its snapshot is no longer
	cut.
- **V4 light and warning sound at motion**: the camera's page, MQTT and Home
	Assistant can now set if motion turns the light on and for how long, and if
	the camera makes a warning sound, with its type and interval.
- **V4 light brightness**: 100% gave only about 39% of the full level, because
	the camera counts to 255. The same number now gives a brighter light. A
	change of the brightness also turns the light on.
- **Settings that Wyze refuses**: for the newer cameras, such as the Lake and
	Gwell ones, some refused settings looked like a success. They now give an
	error.
- **FFmpeg sources over the go2rtc API**: go2rtc now refuses an `ffmpeg:` source
	with quotes, or with a `video`, `audio`, `input`, `output` or `raw` value that
	is not the name of a template, such as `#raw=-an`. This stops a client of the
	API from adding FFmpeg arguments. A source in `GO2RTC_EXTRA_STREAMS` or in the
	go2rtc YAML has no such limit, so put your own arguments there.
- **go2rtc**:
	- A HomeKit camera in `GO2RTC_EXTRA_STREAMS` no longer runs out of free
		streams after some stops and starts.
	- An RTSP address in `GO2RTC_EXTRA_STREAMS` can have an IPv6 host with no
		brackets, also with a login.
	- When the go2rtc API has a login, a web page on another address can use it.
		The API refused the CORS preflight of the browser.
- **OG**: no more **Spotlight brightness** and **SD Card Used**, because the
	camera does not have them
	([#213](https://github.com/IDisposable/docker-wyze-bridge/issues/213)).
- **Log**: the reply of a Gwell camera to a pan command could start with a wrong
	character
	([#222](https://github.com/IDisposable/docker-wyze-bridge/issues/222)).

## 5.11.0-edge

Edge builds are numbered `5.11.0-edgeYYYYMMDDHHMM`.

**Changes**

- **Charging state of a battery camera**: the Solar Cam Pan, the Battery Video
	Doorbell, the Battery Cam Solar, the Battery Cam Pro and the Doorbell Duo
	now show it on the camera's page and as a **Charging** sensor in Home
	Assistant. MQTT also has the number of the power source
	(`power_source`). We do not know the meaning of the numbers; tell us what
	yours shows on the battery, on wires and on a solar panel. Not tested on a
	real camera yet.
- **microSD card state**: the Lake cameras (Pan v4, Bulb Cam Pan, Solar Cam Pan,
	Battery Video Doorbell and others), the Battery Cam Pro, the Floodlight Pro
	and the `GW_` cameras but the Doorbell Pro now show if the card is ready, has
	a fault or is not there, and most of them the used space in percent. It is on
	the camera's page, in MQTT (`sd_card`, `sd_card_used`) and in Home Assistant
	(**SD Card**, **SD Card Used**). Not tested on a real camera yet.
- **More settings for the newer cameras**: wide dynamic range on the Solar Cam
	Pan, Battery Video Doorbell, Bulb Cam 2 and Battery Cam Pro; the dusk or dark
	start of night vision on the Solar Cam Pan and Bulb Cam 2; sound detection on
	the Solar Cam Pan and Pan v4; sound sensitivity on the Solar Cam Pan; and the
	speaker volume on the Bulb Cam 2. Not tested on a real camera yet.
- **Pan cruise and motor speed for the newer pan cameras**: the Pan v4, Bulb Cam
	Pan, Solar Cam Pan and Cam Pan Lite have a **Pan cruise** switch and a **Motor
	speed** from 1 to 3, on the camera's page, in MQTT and in Home Assistant. The
	Cam Pan Lite also has **Motion tracking**. Not tested on a real camera yet.
- **Spotlight brightness** for the OG, the OG v2 and the Battery Cam Pro. The OG
	v2 also has the **Spotlight** switch now. Not tested on a real camera yet.
- **State of the newer cameras**: if Wyze refuses one value that a camera does
	not have, the bridge now reads the others. Before, it showed no power, siren,
	light or battery state for that camera.
- **Settings for all the `GW_` cameras**: the Cam Pan Lite, OG 3X, OG Light, OG
	v2, Window Cam, Window Bird Cam and Doorbell Duo now have the settings that
	the OG and the Pan Duo have: night vision, IR lights, status light, motion
	tagging and sensitivity, rotation, date and time, logo, and record sound. The
	OG v2 and the Window Bird Cam also have wide dynamic range and sound
	sensitivity. Not tested on a real camera yet. A setting that the camera does
	not have gives an error. To turn them off, set `gwell_lenses` to 0 for the
	model in **Model Overrides**.
- **Light on at motion**: the Pan v4, Bulb Cam Pan, Solar Cam Pan, Battery Cam
	Solar, Floodlight Pro, OG v2 and Battery Cam Pro have a **Light on at motion**
	switch, and all but the Battery Cam Pro a **Light time at motion** from 15
	seconds to 5 minutes. The V4 Lite has only the time. On the Pan v4, Solar Cam
	Pan and Battery Cam Pro, **Light on for** turns the spotlight on for a number
	of seconds (MQTT `set/light_for`). Not tested on a real camera yet.
- **Ambient light**: a switch and the brightness for the Floodlight Pro and the
	Solar Cam Pan. We do not know if each Solar Cam Pan has it; one that does not
	gives an error. Not tested on a real camera yet.
- **Warning sound at motion**: a switch, the type (voice or tone) and the
	interval (10 seconds, 30 seconds, 1 minute or once) for the Lake cameras, the
	Floodlight Pro, OG, OG 3X, OG v2, Window Bird Cam and Cam Pan Lite. The Cam
	Pan Duo and the Doorbell Duo have only the switch. Not tested on a real
	camera yet.
- **Garage door**: a V3, V3 Pro or V4 with the Wyze garage door controller now
	shows in Home Assistant if the door is open. Turn on **camera**, **Allow
	Garage Door** (`GARAGE_ENABLED=true`) to open and close it from Home
	Assistant, MQTT (`set/garage_door`), the REST API and the camera's page, which
	asks first. Not tested on a real door yet: be at the door for the first tries.
- **Faster start of a Gwell camera**
	([#218](https://github.com/IDisposable/docker-wyze-bridge/issues/218)):
	an OG, Pan Duo or other Gwell camera on your network can start about
	5 seconds sooner. The bridge waited 5 seconds after a network test, also
	when the answer came at once. If a camera gives no video after the short
	wait, the bridge uses the full wait for it until the next restart. Not
	tested on a real camera yet; tell us how it works.
- **Pan and tilt for the Cam Pan Lite and the Cam Pan Duo**
	([#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184)):
	tap an arrow for a step, or hold it to move. It works from the camera's
	page, the REST API, MQTT (`rotary_action`) and ONVIF, while the live view
	is open and the camera streams over Gwell. The buttons 1 to 4 go to the
	waypoints saved in the Wyze app. Not tested on a real camera yet; tell us
	how it works.
- **Home button for all pan cameras**: the Lake cameras (Pan v4, Bulb Cam
	Pan, Solar Cam Pan), the Cam Pan Lite and the Cam Pan Duo now have it
	too, on the camera's page, in the REST API, in MQTT (`reset_rotation`,
	with a **Go Home** button in Home Assistant) and in ONVIF. They go to the
	home waypoint saved in the Wyze app. If none is saved, the camera resets
	its position; the Cam Pan Lite cannot, and gives an error. Not tested on
	a real camera yet.
- **Power state in Home Assistant**: on the newer cameras, the power switch
	could change back and forth when Wyze gave two different values. The
	bridge now uses the value it reads from the camera's own state.
- **Pan and tilt over ONVIF**: a stop had too little time when the move
	before it was slow, and a command that failed cancelled the stop at the
	end of a move. In both cases the camera could turn to its limit.
- **Directions of the Pan v3**: after a change of the picture rotation in the
	WebUI, moves over ONVIF and MQTT could go the wrong way for a minute. The
	first moves of an upside-down camera that was not connected could too.
- **Power off** from the bridge no longer keeps the stream stopped after a
	restart of the bridge, so a camera that you turn on again in the Wyze app
	comes back. **Stop** still holds across a restart.
- **Stop and start at the same time** could save the wrong one for the next
	restart.
- **MQTT `stream_info`** now changes at once when you change the substream or
	the lens cameras on the **Bridge** tab.
- **Battery Video Doorbell** (`ME_DB1`,
	[#80](https://github.com/IDisposable/docker-wyze-bridge/issues/80),
	[#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162)):
	it sends H.264, and the bridge now asks for that. You can remove the
	`lake_codec` entry for `ME_DB1` from **Model Overrides**.
- **H.265 cameras in the web page**
	([#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141)):
	a browser can say that it plays H.265 and then show nothing. After 15
	seconds of video data with no picture, the page now plays the H.264
	substream, or tells you to turn it on.
- **Battery level without MQTT**: the bridge read the battery level of the
	Solar Cam Pan and the other newer battery cameras only with MQTT on. The
	camera's page now has it without MQTT too.
- **Step size for pan and tilt**
	([#223](https://github.com/IDisposable/docker-wyze-bridge/issues/223)):
	choose 5, 15 or 30 degrees for a tap on an arrow. The browser remembers
	it for each camera. The speed is only for a held arrow, and some cameras,
	such as the Pan v3, can have only one speed.
- **`ROTATE_DOOR`** from version 3 has no effect. The bridge now says so in
	the log, and `MIGRATION.md` has the alternatives.
- **`is_doorbell`** (**Doorbell** in **Model Overrides**) is removed. It had
	no effect. The bridge ignores it in the settings that you have.

## 5.10.0-edge

Edge builds are numbered `5.10.0-edgeYYYYMMDDHHMM`.

**Changes**

- **First connection of a Gwell camera**
	([#218](https://github.com/IDisposable/docker-wyze-bridge/issues/218)):
	on a new install, an OG, Pan Duo or other Gwell camera gave no video for
	60 seconds, and then an error. The bridge connected to the camera too soon
	after its search for the Wyze server. It now waits 23 seconds, so the
	first picture takes about 40 seconds. This occurs once: the bridge saves
	the server address.
- **Colors of the Cam Pan Duo**
	([#218](https://github.com/IDisposable/docker-wyze-bridge/issues/218)):
	the picture was green and magenta in Chrome on macOS, because the camera
	sends wrong color values. The bridge corrects them.
- **Alerts with no picture**
	([#219](https://github.com/IDisposable/docker-wyze-bridge/issues/219)):
	the bridge refused the picture or clip of an alert when Wyze sent it
	with a generic file type. It now looks at the file itself.
- **A camera for each lens of the Cam Pan Duo**
	([#222](https://github.com/IDisposable/docker-wyze-bridge/issues/222),
	[#177](https://github.com/IDisposable/docker-wyze-bridge/issues/177)):
	`<cam_name>_lens1` is the top lens and `<cam_name>_lens2` the bottom
	lens. Each one has its own dashboard tile, RTSP stream, snapshot, Home
	Assistant camera and ONVIF device. The dashboard shows the two lens
	tiles in place of the one tile. The stream `<cam_name>` still has the
	two lenses in one picture. The bridge converts the video of a lens while
	someone watches its stream, which uses CPU; the dashboard does not need
	this. Set **One Camera for Each Lens** to off if you do not want them.
	Not tested on a real Cam Pan Duo yet; tell us how it works. If you have
	another camera with two lenses in one picture, try `stacked_lenses` in
	**Model Overrides**.
- **Your own `ffmpeg:` section in Extra YAML** now works together with the
	substreams and the lens streams.
- **Pan and tilt directions of the Pan v3**
	([#223](https://github.com/IDisposable/docker-wyze-bridge/issues/223)):
	left and right, and up and down, were the wrong way around on a camera
	that does not hang upside down. The directions now follow the camera's
	Rotate 180 setting, in the WebUI, over MQTT and over ONVIF. If you
	exchanged the directions in Home Assistant, undo that. For another
	camera that turns the wrong way, set the camera's **Invert Pan and
	Tilt** option.
- **Pan and tilt over ONVIF**
	([#216](https://github.com/IDisposable/docker-wyze-bridge/issues/216)):
	a camera could continue to turn when its connection was slow, for
	example over the internet. The bridge now sends the commands in order
	and tries a failed stop again.
- **Battery cameras stay asleep**
	([#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170),
	[#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162)):
	the dashboard shows the last picture of a battery camera and a **Play**
	button, and does not start the video by itself. Interval snapshots
	leave the camera out, unless the **Cameras** list of the snapshots has
	it or you set **Scheduled snapshots** to On for the camera. If your
	doorbell is on wires, set **Play by itself** to On to get the old
	behavior. The two settings are on the camera's page in the WebUI, in
	**Camera settings**, **Bridge**. The camera's **Wake by Itself** option
	in the add-on does the same as **Play by itself**.
- **Bridge settings on the camera's page**: **Camera settings** has a
	**Bridge** tab to change the play, snapshot, audio, record, substream,
	lens and pan/tilt direction options of a camera with no restart of the
	add-on. A choice there wins over the add-on option; **Default** goes
	back to it.
- **The audio choice stays**: the Audio buttons and the Home Assistant
	audio switch keep their setting after a restart. The choice wins over
	the camera's **Audio** option.
- **Stop stays**
	([#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170)):
	a camera that you stop stays off after a restart or an update, until
	you press Start or Restart.
- **Battery Video Doorbell with no picture**
	([#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162)):
	the new model option `lake_codec` asks a camera for H.264 in place of
	H.265. If this doorbell connects but gives no picture, set `h264` for
	`ME_DB1` in **Model Overrides** and tell us the result.
- **Night vision for one lens of the Cam Pan Duo**
	([#220](https://github.com/IDisposable/docker-wyze-bridge/issues/220)):
	for local programs that use the control API of gwell-proxy, a request
	with `{"modes":["","on"]}` changes the second lens only.
- **Spotlight brightness of the Bulb Cam and Floodlight v2**
	([go2rtc#5](https://github.com/IDisposable/go2rtc/pull/5), thanks to
	DenIrkhin): 100% gave only 39% of the full light, and the level that
	the bridge showed did not agree with the Wyze app. If an automation
	sets the brightness of one of these lights, the light is now brighter
	for the same number.

## 5.9.0-edge

Edge builds are numbered `5.9.0-edgeYYYYMMDDHHMM`.

**Changes**

- **Video from the camera's own RTSP server**, for a Cam v3, Pan v3 or
	Cam v4 whose firmware has it. Turn on RTSP in the camera's Advanced
	Settings in the Wyze app, and put the address with the login in the
	camera's **RTSP URL** option. The camera controls continue to work. If the
	RTSP server fails, the camera goes back to the normal connection. Tested
	on the video of a V3; tell us about the other models.
- **TUTK cameras on another network**
	([#216](https://github.com/IDisposable/docker-wyze-bridge/issues/216)):
	when a camera such as the Cam v3 or Cam v4 is not on your network, the
	bridge asks the TUTK servers for its address and connects to it over
	the internet. A VPN or port forwarding is not necessary. If you set
	`is_webrtc=true` in **Model Overrides** for this, remove it to try
	TUTK. Some routers do not permit the connection; then a V4 goes to
	WebRTC as before. Tested on a V3 and a V4, not on the Pan v2 or Pan v3.
	Set **Cameras on Another Network** to off to stay on your network.
- **Full-size H.264 substream**: set **Substream Codec** to `h264` for a
	camera, and its `<cam_name>_sub` stream is H.264 in the full size of
	the camera. It is for a camera that sends H.265, such as the Pan v4,
	and an NVR that needs H.264, such as UniFi Protect
	([#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141)).
	The bridge converts the video only while someone watches, but this
	uses much CPU. On a small host, set the camera's **Substream Width** to
	1280 instead.
- **Full resolution on the Doorbell V1**
	([#101](https://github.com/IDisposable/docker-wyze-bridge/issues/101)):
	quality `hd` gave 640x480. It is now 1728x1296, and `sd` is 640x480.
- **Sound of the Bulb Cam Pan**
	([#161](https://github.com/IDisposable/docker-wyze-bridge/pull/161)):
	the stream had a silent audio track, which also stopped Frigate
	recordings. It now has the camera's sound. If you set **Audio** to off
	for this, you can turn it on again.
- **Siren of the Bulb Cam Pan**, when **Siren** is on in the options. It
	works only while the camera's stream runs. Not tested on hardware yet.
- **Camera controls for more cameras**. The controls of the OG are tested.
	If a control on another model does not work, tell us the model and the
	firmware:
	- Siren, power, notifications and Reboot on the Cam Pan Duo, Cam Pan
		Lite, Window Cam, OG Light, OG v2 and Window Bird Cam. The Doorbell
		Duo has no siren. The spotlight of the Cam Pan Duo.
	- Status light, IR lights, motion tagging and the dusk or dark setting
		of night vision on the OG and the Cam Pan Duo.
	- Night vision, IR lights, status light, motion tagging, siren and
		battery level on the Battery Video Doorbell.
	- Dusk or dark for night vision on the Pan v4 and the Bulb Cam Pan.
	- Reboot on the OG and the OG 3X.
	- Newer firmware of the Pan v4 and the Solar Cam Pan takes the light,
		and on the Solar Cam Pan the siren, on the live stream. The bridge
		now sends them there first.
	- The camera page shows the current settings of these cameras that are
		in the Wyze cloud.
- **Camera settings panel**: the camera page has a bar below the video, and
	its **Camera settings** button opens a panel with tabs. You see the
	video while you change a setting, and you do not scroll. The pan and
	tilt pad is on its own tab. A button pulses until the camera confirms the
	setting.
- **Faster settings on the OG and the Cam Pan Duo**: the panel now shows the
	current values of these cameras. It connects to the camera's settings when
	it opens, so a change does not have to wait for that. A change still takes
	about 10 seconds, because the camera reports it late.
- **New camera settings**, on the page, in MQTT and in Home Assistant. A
	camera shows only the ones that it takes. They are tested on the V3, the
	V4 and the OG:
	- Date and time on the picture, the Wyze logo, recorded sound, and the
		sensitivity of motion detection on most cameras.
	- Motion sensitivity (1 to 5), wide dynamic range, night vision, date
		and time, logo and recorded sound on the Doorbell Pro. Not tested on
		a doorbell yet.
	- Sound detection and its sensitivity on cameras such as the V3 and V4.
	- Rotate 180 degrees on most Lake cameras, the Floodlight Pro, the OG
		and the Cam Pan Duo.
	- Spotlight brightness on the V4, Floodlight v2, Bulb Cam and others,
		and a light that flashes with the siren.
	- The lamp of the Bulb Cam Pan and Bulb Cam 2, as a light with
		brightness, white temperature and color.
	- Motion tracking on the Pan v4, Bulb Cam Pan and Solar Cam Pan,
		speaker volume on the Battery Video Doorbell, and power saving on
		that doorbell and the Solar Cam Pan.
	- The siren of the Bulb Cam.
- **New models**, not tested yet: Battery Cam Solar (`ME_BTC`), Cam v4
	Lite (`HL_CAM4B`) and Bulb Cam 2 (`HL_BC2`), all over Lake.
- **Lake cameras keep the top resolution**
	([#215](https://github.com/IDisposable/docker-wyze-bridge/pull/215)):
	a Bulb Cam Pan could go down to 640x360 hours into a stream and stay
	there. The bridge now asks for the top resolution every 12 seconds.
- **H.265 cameras in the web page**: a browser that does not play H.265
	showed no picture. The page now plays the camera's substream there. If
	the camera has none, its page says which option to set.
- **Battery level on the camera page**, for a camera with a battery
	([#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141)).
- **Reconnect button on the dashboard**: a tile with no video shows it.
	The bridge then looks for the camera and connects at once, without the
	retry wait. **Restart Stream** on the camera page does the same.
- **Commands in the debug log**: the log now shows each setting that you
	change.

## 5.8.0-edge

Edge builds are numbered `5.8.0-edgeYYYYMMDDHHMM`.

**Changes**

- **Login back-off**: after a failed Wyze login the bridge waits before
	it tries again, 30 s at first and 15 minutes at most. When Wyze
	limits the bridge, it waits for the time that Wyze gives. Wyze can
	block your address when a login fails again and again.
- **Rate limits**: when Wyze limits a request, all requests to that
	Wyze server wait, not only the login. This includes your commands, for
	one minute at first. The bridge also sees Wyze's warning before the
	limit now; it read the wrong header.
- **Recording restart**: after a long recording ends, it starts again in
	2 seconds. The wait grew with each restart and never became shorter.
- **Cloud controls for the newer cameras**: power, siren, light,
	notifications and motion detection now work on Pan v4, Bulb Cam Pan,
	Solar Cam Pan, Battery Cam Pro, Floodlight Pro, OG and OG 3X. Before,
	Wyze accepted these commands and the camera did nothing. Their state
	is read every 25 seconds, or every 5 minutes for a battery camera and
	the OG 3X. We could not test most of these models, so please report
	how yours works.
- **More settings for the newer cameras**: night vision, status light,
	motion tagging and Reboot now work through the Wyze cloud on Pan v4,
	Bulb Cam Pan, Solar Cam Pan, Battery Cam Pro and Floodlight Pro. So
	does the IR switch, but not on Floodlight Pro. We know no reboot
	command for the OG and the OG 3X, so their Reboot button is gone. Not
	tested on hardware yet, so please report how yours works.
- **Pan and tilt for Pan v4, Bulb Cam Pan and Solar Cam Pan**: the
	arrow buttons in the live view, the Cruise Point select in Home
	Assistant (the waypoints saved in the Wyze app) and ONVIF moves. Open
	the live view first. We have none of these cameras, so please report
	how yours works, and how far one step turns it.
- **Sound for Pan v4, Bulb Cam Pan and Solar Cam Pan**: the stream now
	has the camera's audio. To leave it out, turn off **Audio** for the
	camera. Not tested on hardware yet, so please report how yours works.
- **ONVIF device for the substream**
	([#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141)):
	with ONVIF on, a camera that has a substream is also an ONVIF device
	named `<camera>_sub`, with that stream only. It is for an NVR that does
	not play H.265 or does not let you select a stream, such as UniFi
	Protect. An NVR that uses discovery shows the new devices too.
	UniFi Protect takes only one camera from each IP address: a second
	one from the bridge replaces the first. Add it by its port. If you
	adopt one from the list of found cameras, Protect changes between them.
- **ONVIF port for each camera**: turn on **Camera Ports** in the
	**onvif** section and each ONVIF device gets a port of its own. They
	start one above the ONVIF **Port**: 8601 with the default 8600. It is
	for an NVR that takes only a host and a port. **Settings** in the
	WebUI lists the ONVIF devices, and you can change their ports there. A
	port that the bridge uses itself, such as 5080, is refused.
- **ONVIF gives the LAN address**: the bridge put **Host IP** in the ONVIF
	and stream addresses. With a public name there, an NVR on the LAN went
	through the router and failed on a port that the router does not
	forward. A client now gets the address it used itself.
- **ONVIF Device Manager live video**: with **Stream Auth** on and a
	special character in the password (such as `@`, `!` or `#`), it showed
	thumbnails but NO SIGNAL for live video. go2rtc now accepts the login
	as that program sends it.
- **Battery level**: a Home Assistant sensor for Outdoor, Outdoor V2,
	Battery Cam Pro, Solar Cam Pan, Doorbell Pro and Doorbell Duo.
	For another battery model, set `is_battery` in **Model Overrides**.
- **Camera list retry**: when the camera list fails to load, the bridge
	tries again after one minute, not after **REFRESH_INTERVAL**.
- **A camera that is off**: the error for a Lake camera now says so.
- **OG spotlight**
	([#213](https://github.com/IDisposable/docker-wyze-bridge/issues/213)):
	the OG has a Spotlight switch in Home Assistant and on its page. The
	switch also shows a light that motion or a Wyze rule turns on, up to
	25 seconds late. It can miss a light that is on for less time.
- **Pan v1 and other cameras with TUTK SDK 3.1**
	([#203](https://github.com/IDisposable/docker-wyze-bridge/issues/203)):
	the login worked, but the camera ignored each command and gave no
	video. go2rtc now uses the newer command format when the camera's
	login reply asks for it. Not tested on hardware yet, so please report,
	also if a camera that worked before gives no video now.
- **Secrets are hidden**: the Configuration tab shows the Wyze API key,
	the TOTP key, the REST API token and Stream Auth as passwords, with a
	button to reveal them.
- **V4 spotlight**: the Home Assistant switch and the new buttons on the
	camera page turn the V4's own light on and off. They had no effect
	before. The switch also shows a light that motion or the Wyze app
	turns on, up to 25 seconds late.
- **IR range**: a camera with far and near IR LEDs has an IR Range select
	(`off`, `near`, `far`) in Home Assistant and buttons on its page. They
	show after the camera's first live view. The IR switch still works: on
	is the far LEDs, and off turns off both.
- **Night vision at dusk or in the dark**: a V3 or V4 has a Night Vision
	Trigger select (`dusk`, `dark`) in Home Assistant and buttons on its
	page. It says when night vision on Auto switches on. They show after
	the camera's first live view.
- **Gwell for each camera with a `GW_` model code**: Pan Duo, Doorbell
	Duo, OG 3X and Cam Pan Lite now stream directly on your LAN, as the
	OG does. So does a `GW_` model that the bridge does not know. The
	Doorbell Pro stays on WebRTC. The Pan Duo now shows both lenses in one
	picture ([#177](https://github.com/IDisposable/docker-wyze-bridge/issues/177)).
	If Gwell fails 5 times, the bridge tries WebRTC. We could test only the
	OG here, so please report how yours works, above all the Doorbell Duo
	([#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170))
	and the Cam Pan Lite
	([#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184)).
	To put the Pan Duo back on WebRTC, set `is_webrtc` for `GW_DUO` in
	**Model Overrides**.
- **`GWELL_ENABLED` off**: a Gwell camera now uses WebRTC. Only the OG is
	skipped, because it has no WebRTC.
- **Battery Video Doorbell** (`ME_DB1`,
	[#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162)):
	it streams over Lake, like the Pan v4. Not tested on hardware yet, so
	please report how yours works.
- **OG night vision**: the first click could fail with a red button just
	after the live view opened. The bridge now tries again by itself, so
	that click can take about 30 seconds.
- **Two or more Gwell cameras at once**: Wyze refuses a second connection
	within about 20 seconds of the first. The second camera then failed
	and waited before it tried again. The bridge now starts them 23
	seconds apart, so on a page with several of them the video comes one
	camera after the other.
- **A camera that stayed black on the camera page**: after one bad video
	frame, Chrome could try to connect every 15 seconds and never show the
	camera again until you reloaded the page. It now starts to play again.
- **Short stops with a spinner on the camera page**: the page deleted
	video that it was about to show. This stopped OG and Doorbell Pro
	about every 10 seconds, and other cameras when Wi-Fi lost a part of
	the video.
- **A camera with no picture after a restart**: when you opened the
	camera page before a camera was connected, its tile stayed black
	until you reloaded the page. The video now starts by itself.
- **Late status on the camera page**: the page lost its connection for
	status changes about every minute, and could miss a change. It now
	keeps the connection, and reads the status again after a break.
- **Manual IPs for Gwell cameras**: the bridge no longer searches your
	network for a camera that has a manual IP, and no longer shows "Not
	on this LAN?" for it.
- **No Spotlight switch on a camera with no light**: it is gone from
	Cam v1, Cam v2, Pan v1, Pan v2 and Pan v3, unless the camera has a
	light accessory.

## 5.7.0-edge

Edge builds are numbered `5.7.0-edgeYYYYMMDDHHMM`.

**Changes**

- **Pan v4, Bulb Cam Pan and Solar Cam Pan** (`HL_PAN4`, `HL_BCP`,
	`ME_WCO3`) stream over Lake, Wyze's Agora service
	([#161](https://github.com/IDisposable/docker-wyze-bridge/pull/161),
	[#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141),
	[#147](https://github.com/IDisposable/docker-wyze-bridge/issues/147)).
	We have none of these cameras, so please report how yours works.
	The video is HEVC with no audio. For H.264, turn on
	**go2rtc.substream** and use `<cam>_sub`. The session with the
	camera runs while the stream has a viewer, and for
	**camera.lake_linger** (`LAKE_LINGER`, 15 s) after the last one
	leaves. Thanks to t0nyz0 and seitzbg for the protocol work.
- **Model overrides**: `is_lake`, `lake_resolution`, `lake_sealed` and
	`lake_wakeup`.
- **Faster camera pages**: a camera's session stays open for 30 s after
	its last viewer leaves, so a move from the dashboard to the
	camera's page does not connect again. **camera.stream_linger**
	(`STREAM_LINGER`) sets the time, `0` turns it off. A frozen camera
	does not linger.
- **Gwell linger**: **gwell.linger** (`GWELL_LINGER`) sets how long the
	session of an OG or a Window Cam stays open after its last viewer
	leaves. The default is still 45 s.
- **Old variable names**: at startup the bridge logs a warning for
	each variable name from before 4.0 that is set, such as `WB_AUTH`,
	`WB_IP`, `SNAPSHOT_INT` and `IMG_DIR`, with its new name. The
	bridge still ignores the old names. The full list is in
	MIGRATION.md, "Env Variable Renames".

**Fixes**

- **A slow camera could lose its new connection**: after a failed
	connection, the health check could restart the stream while a player
	was already connecting again. It now lets that connection finish.
- **Migration guide**: the Quick Start uses the `latest` image tag
	(there is no `go` tag) and points to Breaking Changes first. "What
	Works the Same" now gives the new names of the renamed variables.
	The image size claim is gone.
- **ONVIF ports**: the README compose example has commented lines for
	8600 (ONVIF) and 1984 (the ONVIF snapshot URI), and
	`ONVIF_ENABLED=true`.
- **Wyze cloud use**: the add-on docs say what needs the Wyze cloud:
	the login and camera list (with a Wyze API key), and the WebRTC
	setup of doorbells and other WebRTC cameras.

## 5.6.0-edge

Edge builds are numbered `5.6.0-edgeYYYYMMDDHHMM`.

**Changes**

- **A Web UI control for each MQTT command**: the detail page shows a
	control only for a camera that can take it, with the same rules as
	the MQTT discovery entities. New: stream Stop and Start, Audio on
	and off, status light, IR LED, motion tagging, bitrate, FPS and
	Take photo (TUTK); motion detection; notifications; siren (TUTK,
	with `SIREN_ENABLED`); power on and off (cloud); pan cruise,
	motion tracking and cruise points 1 to 4 (pan cameras). Siren on
	and power off ask first. The page reads the current status light,
	IR LED, motion, bitrate and FPS values over the live TUTK session
	and marks them. A change goes to the MQTT state topic. A failed
	button shows the error in its tooltip. Each button sends its
	command on V3 and V4 cameras.
- **Sidecar restart in the Web UI**: the metrics page has a Restart
	button for go2rtc and gwell-proxy, the same as MQTT
	`bridge/<sidecar>/restart`.
- **REST**: `POST /api/cameras/{name}/stream`, `/power` and
	`/photo`; `/ptz` takes `cruise`, `tracking` and `point`;
	`POST /api/sidecars/{name}/restart`. See the README, "Camera
	controls".
- **Add-on docs**: DOCS.md says why the add-on needs host networking,
	and why the edge and stable add-ons cannot run at the same time.
	DOCS.md and the README say that the go2rtc API on port 1984 has
	no auth on the LAN unless `stream_auth` or the go2rtc API user is
	set.

**Fixes**

- **Siren from REST**: `POST /api/cameras/{name}/property` with
	`siren` now needs `SIREN_ENABLED`, the same as MQTT `set/alarm`.
	It also takes the MQTT name `alarm` and sends the state to the
	MQTT `alarm` topic.
- **Settings readback on a closing session**: when a detail page
	opened from the dashboard, the read of the current values hit the
	dashboard's closing go2rtc session and stopped, so no value was
	marked. The bridge now treats that error as "no live session", and
	the page and the MQTT readback try again.
- **WebRTC camera offline** ([#209](https://github.com/IDisposable/docker-wyze-bridge/issues/209)):
	go2rtc stops the dial to an offline WebRTC (KVS) camera after
	20 s and closes its sockets, so a client that gives up on the
	camera no longer leaves an open socket and goroutine behind.
	Also in stable 5.5.1.
- **Other go2rtc WebRTC sources with no answer**: a
	`GO2RTC_EXTRA_STREAMS` source that pulls WebRTC from another
	go2rtc (`webrtc:ws://...`) or from OpenIPC (`#format=openipc`) also
	stops its dial after 20 s when the peer does not answer.
- **go2rtc panic on a failed reconnect**: go2rtc no longer panics when
	the last viewer leaves while a reconnect dial fails. Also in stable
	5.5.1.
- **Ports**: WebRTC media uses 8889 on TCP and UDP. The image, the
	compose file and the README now map 8889/udp, and no longer list
	8888 and 8189/udp, which nothing listens on. HLS is on 5080 at
	`/hls/<camera_name>.m3u8`. The image also exposes 8600 (ONVIF).

## 5.5.0-edge

Edge builds are numbered `5.5.0-edgeYYYYMMDDHHMM`.

**Changes**

- **OG cameras on demand**: go2rtc pulls a Gwell P2P camera (OG,
	Window Cam) from gwell-proxy as MPEG-TS over loopback HTTP. The
	camera's P2P session starts with the first viewer, snapshot or
	recording, and stops 45 s after the last one leaves, so the first
	picture takes some seconds. gwell-proxy stamps the frames itself
	at the measured frame rate, and it no longer runs ffmpeg.
	gwell-proxy starts with the bridge when `GWELL_ENABLED` is on, so
	an OG found after start-up streams with no restart, and go2rtc.yaml
	has no Gwell entries. Not yet tested on a camera.
- **`GWELL_PORT`** (`gwell.port`, default 5081): the port on
	127.0.0.1 where gwell-proxy serves the cameras.
- **Removed**: `GWELL_KEEP_PUBLISHER` (`gwell.keep_publisher`) and
	`GWELL_FFMPEG_LOGLEVEL` (`gwell.ffmpeg_log_level`). A viewer now
	stays connected while gwell-proxy connects a camera again.
	Remove the two options from the add-on configuration.
- **Night vision on the Cam Pan Duo and the OG**: MQTT
	`set/night_vision` and the detail page set it through gwell-proxy,
	over a short Gwell control session. The state is published when the
	camera shows the new value, some seconds after the write. Needs
	`GWELL_ENABLED`. The Duo protocol is from PR #195; not yet tested
	on a camera here, and the OG setting layout is not verified.
	`MODEL_OVERRIDES` `gwell_lenses` (models list field `gwell_lenses`)
	turns it on for another Gwell model.
- **External go2rtc** (`GO2RTC_URL`): gwell-proxy listens on loopback
	only, so an external go2rtc must share the bridge's network
	namespace (for example host networking) to pull OG cameras.
- **Spotlight buttons** ([#205](https://github.com/IDisposable/docker-wyze-bridge/issues/205)):
	the detail page has Spotlight On and Off for a camera with its own
	light (Floodlight V2, Bulb Cam) or a light accessory. They send the
	same command as MQTT `set/spotlight`.
- **Crash report kept**: when the bridge crashes, the report also goes
	to `crash.log` in `/config`. The next start logs it at error, adds
	it to the Web UI event log and keeps it as `crash.prev.log`.

**Fixes**

- **A panic no longer stops the bridge**: a panic in a background task
	(a camera connect, a snapshot, an MQTT command, a Gwell session) is
	logged at error with its stack, and only that task stops. A Gwell
	session that panics closes and connects again. Loops such as
	discovery and the pollers start again after a short wait. Before,
	any panic stopped the bridge or gwell-proxy.
	The count of recovered panics, by goroutine name, is on MQTT
	(`sensor.wyze_bridge_panics`, `sensor.wyze_bridge_gwell_proxy_panics`),
	on Prometheus (`wyze_bridge_panics_recovered_total`) and on the
	`/metrics` page, so a part that keeps failing shows.
- **OG timestamps** ([#207](https://github.com/IDisposable/docker-wyze-bridge/issues/207)):
	the OG stream keeps one clock when the Gwell P2P session connects
	again, so Home Assistant's `stream` no longer stops with
	"Timestamp discontinuity detected". Before, each reconnect started
	a new ffmpeg push with new timestamps. Not yet confirmed by the
	reporter.
- **WebRTC substream**: `go2rtc.substream` on a WebRTC camera (the
	Doorbell Pro, the Doorbell Duo) no longer opens a second Wyze
	session. The two sessions broke each other, so the doorbell
	stream dropped when an NVR such as UniFi Protect pulled both
	streams. `<cam>_sub` is now a copy of the main stream, or a 640
	transcode when the main stream asks for a profile.
- **V3 stays on TUTK**: Wyze has no WebRTC route for the V3, so TUTK
	failures no longer move it to WebRTC. The new `no_webrtc` model
	override does the same for another model, for example the V3 Pro
	(`HL_CAM3P`), which is not tested.
- **go2rtc config write errors**: when go2rtc adds or removes a
	stream but cannot write its config file (a 400 that starts with
	`yaml:`), the bridge logs a warning and keeps the stream. Before, it
	took the stream as failed.

## 5.4.0-edge

Edge builds are numbered `5.4.0-edgeYYYYMMDDHHMM`.

**Breaking**

- **Flip switches the right way round**: the camera's flip value is `1`
	for the normal image and `2` for flipped. The Web UI's Flip On, the
	MQTT `on` payload and the Home Assistant flip switches sent `1`, so
	On made the image normal. On now flips the image, and a normal
	camera shows its flip switches off. The Wyze app's Rotate 180 is
	both flips on. An automation that sends `on` / `off` or turns the
	HA flip switch on or off now does the opposite: swap on and off.
	The raw values `1` and `2` keep their meaning. Needs the go2rtc
	build in this release.

**Changes**

- **Pan cruise points** ([#105](https://github.com/IDisposable/docker-wyze-bridge/issues/105)):
	MQTT `set/cruise_point` (`1`-`4`, also a Home Assistant select)
	moves a pan camera to a stored cruise point. `set/cruise_points`
	stores a JSON list of `{vertical, horizontal, time}`, and
	`cruise_points/get` publishes the stored list. Needs the go2rtc
	build in this release. Not yet tested with this bridge.
- **Quiet dashboard tiles** ([#136](https://github.com/IDisposable/docker-wyze-bridge/issues/136)):
	a tile that is streaming with live video hides its badges until
	hover. A tile with a problem still shows them.
- **Camera settings shown**: the detail page reads a TUTK camera's
	flip and night vision values over the live stream's session and
	marks the matching buttons. REST: `GET
	/api/cameras/{name}/settings`. Flip and night vision are TUTK
	commands, so the page shows them only for a TUTK camera.
- **Audio off** (`camera.audio`, per camera `audio: false`): a TUTK
	camera's stream now has no audio track and no intercom. The audio
	switch in the Web UI and over MQTT restarts a streaming TUTK
	camera's stream.
- **Faster connects** ([#188](https://github.com/IDisposable/docker-wyze-bridge/issues/188)):
	after go2rtc finds video, it waits at most 2 s for audio, not 5 s.
	Some cameras, such as the V1, say they have audio and send none.
- **V1 substream** ([#188](https://github.com/IDisposable/docker-wyze-bridge/issues/188)):
	the V1 (`WYZEC1`) streams only 1080p, so `go2rtc.substream` makes
	no `_sub` stream for it. Use `substream_width` for a smaller one.
- **Floodlight V2 and Bulb Cam light** ([#205](https://github.com/IDisposable/docker-wyze-bridge/issues/205)):
	the Spotlight switch now sends the command the Wyze app uses for
	the `HL_CFL2` and `HL_BC` light (K10790). The cloud command was
	accepted, but the light did not change. With no viewer, go2rtc
	opens a short session for the command only. A Bulb Cam streams
	over WebRTC, so it gets a second go2rtc stream, `<cam>_tutk`, for
	the light. Not yet tested with this bridge.
- **Bulb Cam in 2K** ([#124](https://github.com/IDisposable/docker-wyze-bridge/issues/124)):
	at quality `hd` (the default) go2rtc asks the `HL_BC` for the `2k`
	profile, 2304x1296, when `camera.webrtc_profile` is not set. At
	`sd` it asks for nothing, so the camera sends 640x360. Set
	`webrtc_profile: none` to keep 640x360 at `hd`.
- **Floodlight V2 over TUTK** ([#144](https://github.com/IDisposable/docker-wyze-bridge/issues/144)):
	the `HL_CFL2` does not answer TUTK discovery on UDP 32761. go2rtc
	now sweeps the camera's UDP ports for at most 60 s and keeps the
	port that answers, so the camera streams and switches its light
	over TUTK. The new `port_sweep` model override turns this on or off
	for a model. Not yet tested with this bridge.
- **Try WebRTC on a TUTK camera**: the bridge's WebRTC shim now serves
	any camera, so a temporary go2rtc stream
	`webrtc:http://127.0.0.1:5080/internal/wyze/webrtc/<cam>#format=wyze`
	can test WebRTC without a change to the camera's own stream. Shim
	errors and `/api/` sign-in errors are now JSON, so go2rtc shows
	the reason and not "invalid character".
- **Stopped stays stopped**: a camera stopped over MQTT (`state` or
	`power` off) no longer streams again when go2rtc restarts or at the
	next discovery refresh. A start or restart command brings it back.

**Docs**

- `debug.log_level` changes only the bridge's own log. For go2rtc
	lines, turn on `debug.force_iotc_detail`.

## 5.3.0-edge

Edge builds are numbered `5.3.0-edgeYYYYMMDDHHMM`.

The add-on now has `homeassistant_api` access. The bridge uses it to
read the entity registry for the dashboard and, when
`camera.ha_stream_cameras` is on, to add the live cameras.

**After the update**, reload the browser page before you open the
add-on Configuration tab. A page that was open during the update keeps
the old options, and the new `camera.ha_stream_cameras` option does
not show
([home-assistant/frontend#57118](https://github.com/home-assistant/frontend/issues/57118)).

**New**

- **Live video in Home Assistant**: turn on
	`camera.ha_stream_cameras` and the bridge adds a Generic Camera
	for each camera, `camera.wyze_<mac>_live`, with its RTSP stream.
	Home Assistant plays it live in its own cards and with its own
	go2rtc; the MQTT camera has snapshots only. The bridge adds each
	camera when it starts to stream and never deletes one. Off by
	default.
- **Generic camera names**: each Generic Camera takes the name of its
	MQTT camera device with ` (generic)` after it, and the same area.
	For example, `Office Camera (generic)` in `Marc's Office`, not
	`127_0_0_1`. A name or area you set stays. A Generic Camera from
	an earlier 5.3.0 edge build keeps its `<camera> Live` name; delete
	it in **Settings > Devices & services > Generic Camera** and the
	bridge adds it again when the camera next streams.
- **Dashboard download**: the Web UI's Settings page has a **Download
	dashboard.yaml** link when MQTT is on. The add-on no longer writes
	`wyze_bridge_dashboard.yaml` to its config folder at startup; you
	can delete an old copy.

**Fixes**

- **Ready-made dashboard** (`/dashboard.yaml`): the entity IDs come
	from Home Assistant's entity registry, so the cards show your
	entities, also renamed ones. The recording entity is a switch. A
	camera with a live camera plays live. The **Diagnostics** card
	opens the add-on's Web UI at `/app/<slug>`; the old
	`/hassio/ingress` link opened the default dashboard.
- **MQTT entity IDs**: discovery sends `default_entity_id`, for
	example `camera.wyze_<mac>`. Home Assistant uses it only for new
	entities; the entities you have keep their IDs.
- **`FORCE_IOTC_DETAIL=true`** (add-on `debug.force_iotc_detail`)
	now also logs go2rtc's Wyze handshake for each camera at trace
	level.
- **Old non-DTLS cameras** ([#203](https://github.com/IDisposable/docker-wyze-bridge/issues/203)):
	for a camera with no DTLS (for example a V2 or Pan v1 on the RTSP
	firmware), go2rtc now logs in and sends commands as the mrlt8
	bridge did. The first command timed out with `K10001 failed`. A
	probe that waits for audio no longer ends the stream. The Wyze Cam
	V1 (`WYZEC1`) gets no resolution command, which dropped its link.
	Tested on a V1 with firmware 3.9.4.35; not yet on a V2 or Pan v1.

## 5.2.0-edge

Edge builds are numbered `5.2.0-edgeYYYYMMDDHHMM`.

**After the update**, reload the add-on Configuration page before you
save. A page loaded before the update has no `alerts` or `onvif`
section, and the save fails with `Missing option`.

**New**

- **ONVIF, one device per camera** (#34): turn on `onvif.enabled`
	and each camera is its own ONVIF device at
	`/onvif/<cam_name>/device_service` on port 8600, with WS-Discovery,
	a stable UUID from its MAC, and PTZ for pan cameras on TUTK.
	`camera.options[].onvif_port` gives a camera a port of its own. Off
	by default. When the ONVIF user is the `STREAM_AUTH` user, the
	stream URI carries it, for NVRs such as UniFi Protect. A digest
	login must have a `Created` time within 5 minutes of the bridge
	clock and a nonce that was not used before. Not tested on an NVR
	yet; reports are welcome.
- **Substreams** (#103): a `<cam>_sub` stream for grid views and NVR
	detect streams. Off by default.
	- `go2rtc.substream` (`SUBSTREAM`), per camera
		`camera.options[].substream`: a TUTK camera's own SD channel,
		with no transcode. A WebRTC camera gets a second Wyze session
		that asks for no profile, so the camera sends its lowest; it is
		lower than the main stream only when `webrtc_profile` is set.
		Not tested on a doorbell yet.
	- `go2rtc.substream_width` (`SUBSTREAM_WIDTH`), per camera
		`camera.options[].substream_width`: go2rtc transcodes the
		camera's stream to this width (up to 1280) with ffmpeg, only
		while the substream has a viewer. Works for all cameras. From
		Sam Teasdale's fork.
	- The width wins when both are set. `false` or `0` turns one
		camera's substream off.
- **Camera settings read back**: Home Assistant shows changes made in
	the Wyze app.
	- TUTK cameras: status light, night vision, IR LED, flip, motion
		detection, motion tagging, bitrate, fps and resolution, read
		from the camera every minute while it has a live session. The
		bridge never wakes a camera for this.
		`wyzebridge/<cam>/<setting>/get` reads them at once and wakes
		the camera.
	- All cameras: notifications, siren and the light accessory from
		the Wyze cloud every 5 minutes, and motion detection for a
		camera with no TUTK session. Not for `LD_CFP`, `AN_RSCW`,
		`GW_GC1`, `GW_GC2` and `HL_PAN4`, whose settings are on a Wyze
		service the bridge does not use yet.
- **New Home Assistant entities**:
	- Per camera: `Reconnect` button (drops and opens the stream; the
		camera keeps running), `Notifications` switch, and `Wi-Fi
		Signal` and `RSSI` sensors when the Wyze device list has them.
	- `Stream OK` binary sensor and `Video` sensor (`unknown`, `idle`,
		`live`, `no_video`) with the last go2rtc error as attributes
		(#189). The camera's `state` still says only that go2rtc
		accepted the stream.
	- Bridge device: version sensor; for go2rtc and gwell-proxy a
		`Problem` binary sensor, a `Restarts` sensor and a `Restart`
		button (topics `wyzebridge/bridge/go2rtc/restart` and
		`wyzebridge/bridge/gwell_proxy/restart`). go2rtc comes back in
		2 seconds and the bridge adds its streams again.
- **Docker `HEALTHCHECK`**: the standalone image checks `/api/health`
	every 30s. The add-on uses its Supervisor watchdog as before.

**Camera settings**

- **Local first**: night vision, IR LED, flip, status light, motion
	tagging, bitrate and fps go over the camera's local session.
	go2rtc connects to a camera with no viewer for the command, which
	can take up to 45s for a sleeping camera. Status light, motion
	tagging, bitrate and fps were refused before.
- **Local, then cloud**: spotlight, siren and motion detection go
	local when the camera has a live session, then to the Wyze cloud.
- **Right cloud IDs**: night vision and bitrate wrote cloud `P3`,
	which is camera power. Motion detection and notifications now use
	`P1047` / `P1001` and `P1`. The Outdoor Cam (`WVOD1`, `HL_WCO2`)
	uses `P1029`.
- **Garage door controller** (`HL_CGDC`): on a camera with this
	accessory, the cloud light property is the door. The bridge no
	longer writes it for the spotlight, and the camera has no
	`Spotlight` switch.
- **Camera power follows the Wyze app** (#81): the Power switch sends
	the cloud `power_on` / `power_off`, and its state comes from the
	Wyze device list at each refresh (`camera.refresh_interval`, or the
	Rediscover button). The Power and stream switches show the result
	of the command, and a failed power command puts the switch back.

**Fixes**

- **WebRTC streams connect again** (#201): go2rtc skips the empty
	frames that Amazon KVS signaling sends. Every WebRTC camera failed
	with `unexpected end of JSON input`. Also in stable 5.1.1.
- **No panic on a verbose probe without audio** (#188): with
	`verbose=true`, a camera that sends no audio no longer crashes
	go2rtc's Wyze probe.
- **Gwell P2P: offline cameras** (#157): one offline Gwell camera on
	the account no longer stops the device list for all of them. A
	camera that is not in the list now fails and retries; it no longer
	shows the video of a different camera.
- **Gwell P2P with `GO2RTC_URL`**: gwell-proxy publishes OG cameras
	(`GW_GC1`, `GW_GC2`) to the external go2rtc's RTSP port, not to the
	bridge's own loopback.
- **Window Cam (`GW_WC`)**: gwell-proxy publishes at 20 fps, the
	camera's native rate. Other Gwell cameras stay at 15 fps.
- **Sidebar panel with `bridge.auth` on** (#196): requests from the
	Supervisor ingress gateway no longer need the username and
	password. Direct access on port 5080 still asks for them.
- **Per-camera audio and record off**: in `camera.options[]`,
	`audio: false` and `record: false` were ignored. They now apply.
- **`/api/version`**: `go2rtc_version` and `go2rtc_revision` come from
	the running go2rtc. The field said `1.9.14` in all builds.

**Supervision**

- **MQTT waits for the broker**: when the broker is not up at bridge
	start, the bridge tries again every 15s. MQTT stayed off until the
	next restart.
- **go2rtc with a dead API restarts**: when go2rtc's API fails 3
	checks in a row, 30s apart, the bridge kills go2rtc, starts it
	again and adds the streams back. Before, only a go2rtc that exited
	was restarted.
- **gwell-proxy supervision**: a gwell-proxy crash dump is logged at
	error, and the exit message has its last output line. The restart
	wait starts over after a 5 min run. When the bridge stops or kills
	gwell-proxy or go2rtc, their ffmpeg children stop too.
- **Stuck gwell-proxy restarts**: gwell-proxy reports each camera's
	data to the bridge every 10s. When the reports stop for 1 min, or
	no camera has sent video for 5 min, the bridge restarts it. One
	camera that still streams keeps it running.

**Add-on**

- **Configuration tab**: each field shows its name and help text; the
	nested fields showed their raw keys. New fields: `alerts` (poll
	interval, directory, keep), `record.cmd` and
	`camera.options[].record_cmd`, `camera.tutk_fallback_threshold`,
	`camera.refresh_interval`, `bridge.stun_server` and
	`gwell.ffmpeg_log_level`. A Home Assistant install whose add-on
	store tracks `main` gets the options of the edge image it runs,
	`onvif` included.

**Removed**

- The env vars `GWELL_RTSP_PORT`, `GWELL_CONTROL_PORT`,
	`GWELL_LOG_LEVEL` and `OFFLINE_TIME` had no effect and are gone.

## 5.1.0-edge

**Updates**

- Edge builds are numbered `5.1.0-edgeYYYYMMDDHHMM`. Home Assistant
	did not offer the `X.Y.Z-edge.YYYYMMDD.HHMM` builds as updates.
	Installs whose stamp ends in a time before 10:00 UTC (for
	example `.0011`) are not valid SemVer, so Home Assistant cannot
	compare them and shows no update.
- Release builds now use the go2rtc fork too, pinned to a commit of
	its `edge` branch. Features that needed the fork are no longer
	edge only.
- **OG streams over Gwell P2P**: `GW_GC1` uses gwell-proxy
	LAN-direct by default. The OG does not answer a WebRTC offer, and
	the cloud relay does not keep a stream up. A `models.overrides`
	entry for `GW_GC1` is no longer necessary. `GW_GC2` (OG 3X) stays
	on WebRTC; it is not tested.
- **Gwell P2P cameras find their LAN IP**: the LAN resolver finds
	the camera by MAC and gives the address to gwell-proxy, so
	`gwell.manual_ips` is necessary only for a camera that ARP cannot
	reach. The WebUI shows the resolver and accepts a pin for these
	cameras. When gwell-proxy starts before the first lookup ends,
	the bridge finishes the lookup before it answers, so the first
	connect is LAN-direct. gwell-proxy uses a new address when it
	next connects.

**Fixes**

- **Gwell docs give the correct default** ([#186](https://github.com/IDisposable/docker-wyze-bridge/issues/186)):
	`gwell.enabled` is `true`. The docs list the stream path for each
	Gwell model.
- **Cam Pan Duo (`GW_DUO`) is in the camera table**
	([#187](https://github.com/IDisposable/docker-wyze-bridge/issues/187)): WebRTC, confirmed on FW 1.0.0.154.
- **New option `gwell.deadman_timeout`** ([#154](https://github.com/IDisposable/docker-wyze-bridge/issues/154)):
	sets `GWELL_DEADMAN_TIMEOUT`, the time with no video before
	gwell-proxy reconnects a camera. Default `30s`, also when no
	video arrives at all.
- When go2rtc cannot get a WebRTC session from the bridge, it logs
	the Wyze error, not `invalid character`.
- **Model overrides set flags to off from the UI**: each
	`models.overrides` entry is now the full flag set for the model.
	A switch that is off sets the flag to `false`. Before, the UI
	could not turn off a flag that the registry turns on, for example
	`is_webrtc` on `GW_GC1`. If an override in YAML sets only some
	flags, add every flag the model needs. The `MODEL_OVERRIDES` env
	var still changes only the flags it names.
- When Wyze returns no stream for a WebRTC camera, the log says
	`no stream returned`, not `missing data array`.
- **Gwell manual LAN IPs match the bare MAC**: `gwell.manual_ips`
	and `GWELL_LAN_IPS` accept the 12-hex MAC (`80482C8E1563`) or
	the full device id (`GW_GC1_80482C8E1563`). Before, only the
	full device id matched, so a bare MAC was ignored.
- **Gwell P2P video status**: the dashboard shows live video for a
	camera that gwell-proxy feeds. Before, an error from before the
	first publish kept the camera at "no video".
	When go2rtc has no video from gwell-proxy, the error reads
	`no video from gwell-proxy yet`, not `unknown error`.
- **`mqtt.enabled: false` turns MQTT off** ([#185](https://github.com/IDisposable/docker-wyze-bridge/issues/185)):
	`MQTT_HOST` turns MQTT on only when `MQTT_ENABLED` is not set.
	Before, the Mosquitto add-on turned MQTT on in all cases.
- **Port 5080 no longer exposes the go2rtc API** ([#153](https://github.com/IDisposable/docker-wyze-bridge/issues/153)):
	`/hls/` accepts only GET and HEAD for a known camera's playlist
	and the HLS session files. `/ws` and `/api/snapshot/{name}`
	accept only known cameras. `/ws` relays only after go2rtc accepts
	the upgrade. The browser's `Authorization` header does not go to
	go2rtc.
- **`STREAM_AUTH` also protects the go2rtc API** ([#153](https://github.com/IDisposable/docker-wyze-bridge/issues/153)):
	when `go2rtc.api_username` and `go2rtc.api_password` are empty,
	go2rtc's API on port 1984 uses the first `STREAM_AUTH` user.
	Clients on loopback do not need credentials. A client on another
	host that uses port 1984, for example Frigate, must now send
	these credentials.
- **Wyze sign-in is safe with many cameras**: API calls that run at
	the same time no longer read the token while a refresh writes it.
	When Wyze refreshes a token but sends no new one, the bridge logs
	in again.
- A device that Wyze lists with missing P2P params is logged at
	warn once, then at debug at each discovery.
- **`GO2RTC_RTSP_PORT` applies everywhere**: gwell-proxy, recording,
	the camera page, `/api/streams` and the MQTT `stream_info` use the
	configured port. MQTT `hls_url` uses `GO2RTC_API_PORT`.
- **MQTT commands keep their order**: commands for one camera run in
	the order they arrive, so a quick siren on then off ends off.
- **Pan/tilt stops reliably**: the camera page sends PTZ commands one
	at a time, so a stop cannot arrive before its move. Switching
	windows during a press cancels the press.
- **PTZ and voice show only for TUTK streams**: an OG, or a camera
	that the fallback moved to WebRTC, no longer shows controls that
	cannot work. Voice is hidden with an external go2rtc.
- **Voice message fixes**: a double click on Record cannot start two
	recordings, and "Send file" works from the keyboard.
- **gwell-proxy no longer drops cameras that wait their turn**: the
	stall timeout starts when the camera's session starts, not when
	it starts to wait for the cameras before it.
- **OG streams through a UDP relay do not stop after 20 s**
	([#173](https://github.com/IDisposable/docker-wyze-bridge/pull/173)): gwell-proxy sends its ACKs to the relay with the
	header the relay needs to forward them.
	A failed handshake waits longer before the next try, up to 1m.
	A reconnect after a stall uses the current token.
	When the camera streams, the next camera starts its handshake 2 s later, not after 15 s.
	New opt-in options: `gwell.stall_timeout` (`GWELL_STALL_TIMEOUT`) ends a session that stops sending video,
	`gwell.reconnect_delay` (`GWELL_RECONNECT_DELAY`) sets the wait before a reconnect, and `gwell.keep_publisher`
	(`GWELL_KEEP_PUBLISHER`) keeps the go2rtc stream open during a reconnect.
- **OG video plays in Safari and Chrome on macOS** ([#174](https://github.com/IDisposable/docker-wyze-bridge/pull/174)):
	gwell-proxy adds the H.264 emulation prevention bytes that OG
	slices lack and drops units it cannot repair. Hardware decoders
	no longer reject the stream.
- **Frozen WebRTC streams recover** ([#197](https://github.com/IDisposable/docker-wyze-bridge/pull/197)):
	the frozen-video check covers WebRTC as well as TUTK. More
	connect errors count toward `TUTK_FALLBACK_THRESHOLD`. A manual
	restart drops the old sockets.
- **The TUTK fallback is reversible** ([#197](https://github.com/IDisposable/docker-wyze-bridge/pull/197)):
	a camera that the fallback moved to WebRTC goes back to TUTK
	after two WebRTC failures in a row.
- **Live view in Safari** ([#199](https://github.com/IDisposable/docker-wyze-bridge/pull/199)):
	on an MSE decode error the player uses WebRTC or HLS and does not
	loop. The MSE buffer stays in limits, and the stall watchdog runs
	during a long decode. HLS playlists through port 5080 point to
	`/hls/hls/`.
- **Bulb Cam (`HL_BC`) streams over WebRTC** ([#172](https://github.com/IDisposable/docker-wyze-bridge/pull/172),
	[#148](https://github.com/IDisposable/docker-wyze-bridge/issues/148)): confirmed on FW 21.1.7.1256.
	The camera sends 640x360 until a viewer asks for more.
	New option `camera.webrtc_profile` (`WEBRTC_PROFILE`, per camera `WEBRTC_PROFILE_<CAM>`): set `2k` and go2rtc asks the
	camera for 2304x1296.
- **Outdoor v1 behind a base station**: the LAN resolver looks for
	the base station, which owns the address.
- The add-on log lists extra go2rtc streams by name only. Their
	source URLs can hold passwords.
- The README notes that a host firewall can cause a TUTK discovery
	timeout ([#175](https://github.com/IDisposable/docker-wyze-bridge/pull/175)).

**Debug**

- With `force_iotc_detail` on and `log_level: trace`, go2rtc logs
	each WebRTC signaling message it sends and receives.

## 5.0.0-edge

Edge catches up with stable **4.7.0** (LAN IP resolver, Settings
page, honest video status, go2rtc supervision; see below) and moves
to go2rtc **1.11.0**: the edge add-on builds the
[IDisposable/go2rtc](https://github.com/IDisposable/go2rtc) fork's
`edge` branch, on Go 1.27.5.

**Camera page**

- **Pan/tilt pad** ([#135](https://github.com/IDisposable/docker-wyze-bridge/issues/135)):
	a d-pad on the detail page for TUTK pan cameras. A tap steps 15°,
	holding moves until release, and the arrow keys do the same.
	`GET`/`POST /api/cameras/{name}/ptz`.
- **Voice messages**: **Record** (browser mic, needs https or
	localhost) or **Send file** plays a clip of up to 60 s through a
	TUTK camera's speaker. `POST /api/cameras/{name}/speak`.
- **Alerts**: Wyze cloud motion and sound events are mirrored with
	their snapshots and clips to `ALERTS_PATH` (`/media/alerts`),
	polled every `ALERTS_INTERVAL` (`1m`) and kept for `ALERTS_KEEP`
	(`7d`). New `/alerts` page, grouped by day with a per-camera
	filter.

**Cameras**

- **Wyze Cam Outdoor v1 (`WVOD1`)** streams through its base station:
	the bridge hands go2rtc the base station's IP, `main_device_dtls`,
	and the parent MAC and ENR.
- **Bulb Cam (`HL_BC`)** goes back to TUTK and passes `model=HL_BC`,
	which turns on the fork's AV retransmission. The WebRTC routing in
	4.6.0-edge never streamed. Not yet confirmed on hardware
	([#148](https://github.com/IDisposable/docker-wyze-bridge/issues/148)).
- PTZ commands send the field names both fork decoders accept.

**Build**

- go2rtc is compiled from `GO2RTC_REPO` at `GO2RTC_REF` (build
	args). Edge builds track the fork's `edge` branch head; stable
	builds pin upstream `v1.11.0`.
- Go 1.27.5.

## 4.7.0-edge

Cameras that moved on the LAN, a WebUI that tells the truth about
video, and a dashboard you can arrange and tune. The Wyze cloud only
knows a camera's IP from the last time it phoned home; after a DHCP
change the bridge kept dialing the old address while the card said
"streaming". The bridge now checks the LAN itself.

- **LAN IP resolver** (`internal/lanresolve`): before a TUTK camera
	is handed to go2rtc, its MAC is verified over ARP at the cloud's
	IP, the last good IP, anything the kernel's neighbor cache or an
	earlier sweep already tied to it, and finally a paced sweep of the
	subnet (capped at a `/22`, backed off per camera). Streaming
	cameras are re-verified every `LAN_IP_RECHECK` (default `2m`) and
	re-registered when they move. ARP requests go unicast to the
	camera's MAC and seed the kernel's neighbor cache, because V3s in
	Wi-Fi power save sleep through broadcasts (which is also why
	go2rtc's own dials timed out on cameras that were right there).
	Needs `CAP_NET_RAW` (Docker default) for ARP; falls back to the
	kernel neighbor cache without it. New env vars `LAN_IP_RESOLVE`,
	`LAN_IP_SWEEP`, `LAN_IP_RECHECK`, also in the add-on's **camera**
	section.
- **Network box** on the detail page: what the cloud reported, how and
	when the bridge verified the camera (cloud address, last known,
	neighbor cache, sweep), how many sweeps missed it, which engine is
	running. Same fields in `/api/cameras` (`lan_ip_source`,
	`lan_ip_verified_at`, `lan_sweep_misses`, `lan_absent`).
- **Pinned address**: for a camera ARP can't reach, type its address
	in the Network box and Pin it. Beats the cloud and the resolver,
	kept by MAC in the state file. `POST /api/cameras/{name}/pin`.
- **Honest video status**: a second badge per camera — `live` /
	`idle` / `no video` — from go2rtc's producer byte counters, its
	`stream=` warnings, and the error frames it sends dashboard players
	(read off the bridge's websocket proxy). Last go2rtc error on the detail page and in
	`/api/cameras` (`video`, `last_video`, `last_error`,
	`last_error_at`); a TUTK `discovery timeout` triggers an immediate
	LAN IP recheck.
- **Dead streams come back by themselves**: a camera whose dial
	failed and has sent no video since, or that something has been
	pulling for a couple of minutes with nothing coming back, gets its
	stream put back by the bridge, waiting twice as long after each try
	that doesn't help (30s up to 10 min) and not at all for a camera
	the LAN sweeps can't hear. A camera nobody is pulling is left alone.
	Failed dials now reach the camera even when go2rtc reports them
	against a copy of its stream (a dashboard panel's ffmpeg leg) or a
	snapshot, and count in `error_count`; video is counted from the
	video track alone, so audio still flowing can't pass for a picture.
	The `streaming` badge turns amber while no video is arriving and
	`/api/cameras` carries `stream_ok`. Doorbells are health-polled
	like every other camera (they were skipped as Gwell models, so
	their video badge never moved).
- **Dashboard players that recover**: tiles start a moment apart and
	ask for one MSE stream each instead of WebRTC and MSE at once; a
	player whose picture stops moving reconnects by itself, backing
	off for a camera that keeps failing. A stream whose connection is
	up but silent (a V3 that dropped off Wi-Fi mid-stream) is
	restarted by the bridge, at most every two minutes, and its
	players sent to reconnect. Tiles keep 2.5s buffered and skip past
	the holes go2rtc leaves when it drops a frame with lost packets.
- A camera heard from in the last 30 minutes that goes quiet is no
	longer swept for (hundreds of ARP requests at a dozing camera were
	knocking it off the bridge for minutes).
- **go2rtc kept alive**: if go2rtc exits on its own the bridge logs
	why (the crash dump used to be dropped), starts it again with a
	backoff and puts every stream back. Calls that change go2rtc's
	stream table now go one at a time, since go2rtc doesn't lock that
	table when it lists or deletes from it, and removing a camera now
	really removes its go2rtc stream (the delete used the wrong
	parameter and did nothing).
- **Ignore list**: 🚫 on any card drops the camera, retracts its HA
	entities and remembers its MAC in the state file; restore from the
	strip at the bottom of the dashboard. A card two LAN sweeps in a
	row couldn't hear shows a "Not on this LAN?" note with the same
	button. `GET /api/ignored`, `POST /api/cameras/{name}/ignore`,
	`POST /api/ignored/{mac}/restore`.
- **Settings page** with camera rules: network scope (any address, or
	local subnets only so another house's cameras are skipped by
	address), extra CIDRs, and name (`*` wildcard) / MAC / model lists
	in block or allow mode. Saved in the state file, applied right
	away, excluded cameras listed with the reason on the dashboard.
	The `FILTER_*` env vars still run first. `GET`/`PUT /api/settings`,
	`GET /api/excluded`.
- **Video quality per camera** on the Settings page (and the detail
	page's HD / SD buttons, MQTT, the API): saved in the state file and
	winning over `QUALITY_<CAM>` / `QUALITY`, applied with one stream
	restart. Changing quality on a doorbell no longer breaks its
	stream.
- **Arrange, lock and rotate tiles**: drag the ⠿ handle, rotate a
	sideways camera's picture with ⟳ (view only), lock the grid. Saved
	in the state file (`GET`/`PUT /api/layout`).
- **Camera controls** on the detail page: flip horizontal/vertical,
	night vision auto/on/off, reboot — via the Wyze cloud, mirrored to
	the MQTT state topics so HA agrees. `POST
	/api/cameras/{name}/property`, `POST /api/cameras/{name}/reboot`.
- **WebUI restyle**: light/dark (follows the OS, ◐ to override),
	header chips, filter box, 16:9 tiles. No new dependencies.
- Cameras sharing a nickname get `_` + the last four of their MAC
	instead of collapsing into one entry.
- `camera_added` / `camera_removed` SSE events now actually fire, and
	a camera dropped after a rename retracts its MQTT entities.

## 4.6.0-edge

**go2rtc customization** — three long-standing issues that all
wanted a piece of the same knob: give the operator control over
go2rtc's ports, its API auth, and the stream set it serves.

- **Basic auth on go2rtc's `/api/*`** ([#123](https://github.com/IDisposable/docker-wyze-bridge/issues/123)):
	set `GO2RTC_API_USERNAME` + `GO2RTC_API_PASSWORD` and the
	bridge configures go2rtc's `api.username/password`, forwards
	Basic auth on every internal API call, and proxies the same
	credentials through the WebUI's HLS + WebSocket paths so
	browsers don't see a login prompt.
- **Port overrides** ([#108](https://github.com/IDisposable/docker-wyze-bridge/issues/108)):
	`GO2RTC_API_PORT` / `GO2RTC_RTSP_PORT` / `GO2RTC_WEBRTC_PORT`
	move go2rtc off `:1984` / `:8554` / `:8889` when something
	else on the host wants them (e.g. Frigate on `:1984`).
- **Extra streams pass-through** ([#106](https://github.com/IDisposable/docker-wyze-bridge/issues/106)):
	`GO2RTC_EXTRA_STREAMS=name=source[,name=source]` registers
	additional streams alongside the Wyze cameras — RTSP, ONVIF,
	`ffmpeg:`, anything go2rtc understands. Camera names always
	win on collision.
- **Verbatim YAML escape hatch**: `GO2RTC_EXTRA_YAML` is appended
	to the managed config after a visible marker for anything the
	typed knobs above don't cover (custom `publish:` / `hass:` /
	ONVIF discovery blocks, etc.).
- HA add-on: new **go2rtc** options section wraps the same
	surface — `api_port`, `api_username`, `api_password`,
	`rtsp_port`, `webrtc_port`, `extra_streams`, `extra_yaml`.

Internal WebUI URL generation (RTSP-copy button, WebRTC copy) now
uses the configured ports instead of hard-coded 8554 / 1984.

- **TUTK camera control over MQTT** and the image now builds
	`IDisposable/go2rtc` at `GO2RTC_REF` instead of downloading
	AlexxIT 1.9.14. New topics: `set/spotlight`, `set/alarm`
	(`SIREN_ENABLED=true`), `set/take_photo`, and pan
	`set/pan_cruise`, `set/motion_tracking`, `set/rotary_action`,
	`set/rotary_degree`, `set/ptz_position`, `set/reset_rotation`.
	Each command needs a live TUTK session. `pan_cruise` and
	`motion_tracking` 404 until the fork publishes those two routes.

- **HA add-on includes gwell-proxy** ([#138](https://github.com/IDisposable/docker-wyze-bridge/issues/138)):
	the stable image and the edge image copy `/usr/local/bin/gwell-proxy`
	from the CI image. Without that file, Window Cam (`GW_WC`) and any
	model flipped back to Gwell P2P log `gwell-proxy binary not found`
	and send no video.
- **WebRTC ICE servers use `urls`** ([#150](https://github.com/IDisposable/docker-wyze-bridge/issues/150)):
	the KVS shim sent each ICE server as `url`. go2rtc reads `urls`,
	so the list was empty and WebRTC cameras gathered host candidates
	only. Remote cameras then failed with no media.
- **Bulb Cam and Pan v4 default to WebRTC** ([#148](https://github.com/IDisposable/docker-wyze-bridge/issues/148),
	[#147](https://github.com/IDisposable/docker-wyze-bridge/issues/147)): `HL_BC` and `HL_PAN4` are WebRTC streamers in
	the model registry. Pan v4 is also a pan camera.
	No `MODEL_OVERRIDES` line is required.
- **Expired Wyze access token forces a new login**
	([#143](https://github.com/IDisposable/docker-wyze-bridge/issues/143)): cloud code `2001` while the saved token still
	looks fresh now drops that token, logs in again, retries the call once, and writes the new token to the state file.
- **`SNAPSHOT_INTERVAL` accepts durations** ([#128](https://github.com/IDisposable/docker-wyze-bridge/issues/128)):
	`60`, `60s`, `5m`, and `1d` all work. `60s` used to be ignored,
	which left snapshots off.

## 4.5.0-edge

Runtime **TUTK → WebRTC auto-fallback** for cameras Wyze crippled
via firmware. When a TUTK-path camera fails to stream 5 times in
a row (configurable via `TUTK_FALLBACK_THRESHOLD`), the bridge
promotes it to the WebRTC path for the rest of the process
lifetime — no operator intervention, no config edits, no restart.
Primarily targets `HL_CAM4` (Wyze V4) hit by the early-2025
firmware update but works for any model Wyze exposes over
mars-webcsrv.

- New env var `TUTK_FALLBACK_THRESHOLD` (default `5`, `0` disables).
- Per-camera `forceWebRTC` flag surfaces in `/api/metrics` as
	`protocol_forced: true` and on the metrics page as `webrtc
	(forced)`.
- Auto-promotion fires the issues registry entry
	`camera/fallback/<name>` (warn severity) so the change is
	visible in `/metrics`, `/api/health`, and
	`sensor.wyze_bridge_config_errors`.
- Manual `MODEL_OVERRIDES=HL_CAM4:is_webrtc=true` still works and
	takes precedence — operator intent wins over auto-fallback.
- Full design + testing notes in `DOCS/TUTK_WEBRTC_FALLBACK_DESIGN.md`.
- MIGRATION.md → Known Issues updated to reflect auto-recovery
	is now the default fix path.

## 4.4.2-edge

Reliability + doc pass driven by open issue triage.

- **Stream auto-recovery** ([#100](https://github.com/IDisposable/docker-wyze-bridge/issues/100)):
	HealthCheck now routes dropped streams through the error/backoff
	path so the 10s reconnect ticker actually picks them up (was
	logging "reconnecting" without reconnecting). `connectCamera` also
	clears any prior go2rtc entry before re-registering so a stuck
	source pool gets fully torn down. Rename-in-Wyze-app orphans are
	reaped by MAC each discovery cycle instead of accumulating stale
	streams forever.
- **Grid audio stays muted** ([#112](https://github.com/IDisposable/docker-wyze-bridge/issues/112)):
	`<video-rtc>` now honors a `muted` attribute proactively, so the
	grid stays quiet even after the browser grants autoplay
	permission from a single-camera click. Detail page is unchanged.
- **Camera-name doc** ([#99](https://github.com/IDisposable/docker-wyze-bridge/issues/99)):
	Expanded MIGRATION.md → "Changed: Camera names" with the specific
	Frigate / HA `camera:` / Lovelace / Node-RED surfaces to update.
- **HL_CAM4 (V4) auto-hint** ([#117](https://github.com/IDisposable/docker-wyze-bridge/issues/117),
	[#92](https://github.com/IDisposable/docker-wyze-bridge/issues/92),
	[#87](https://github.com/IDisposable/docker-wyze-bridge/issues/87)):
	Wyze's early-2025 firmware disabled TUTK on newer V4 units. The
	issues registry now emits a targeted hint when it sees chronic
	TUTK timeouts on an `HL_CAM4` — the fix is a one-line override
	(`MODEL_OVERRIDES=HL_CAM4:is_webrtc=true`) documented in README +
	MIGRATION.md → "Known Issues". Runtime auto-fallback is designed
	for 4.5.

## 4.4.1-edge

Hotfix for [#119](https://github.com/IDisposable/docker-wyze-bridge/issues/119):
OG cameras (`GW_GC1` / `GW_GC2`) worked on 4.3.0 but broke on 4.4.0
for many users. Field reports confirm Wyze's mars-webcsrv WebRTC
backend serves OG hardware reliably, so the default has flipped to
WebRTC. Users on 4.4.0 already applying the `is_webrtc=true` override
can drop it.

- **OG default is now WebRTC** (`GW_GC1`, `GW_GC2`) — no more
	gwell-proxy sidecar spawn for OG-only fleets.

## 4.4.0-edge

Code-review pass + community PRs: hardening, parity, observability,
new camera models, and tests across the bridge. CI appends the
timestamp suffix on each dev push (e.g. `4.4.0-edge.20260629.0400`).

### Camera support

- **AN_RDB1 (Doorbell Pro 2)** routed to the WebRTC path (was silently
	falling through to TUTK).
- **GW_DUO (Cam Pan Duo)** routed to the WebRTC path (mars-webcsrv
	signaling, same backend as the Doorbell Pro) with `is_pan` set.
- **GW_WC (Window Cam)** routed to Gwell P2P (LAN-direct, same path
	as OG cameras). Needs a manual LAN IP — see new HA UI below.
- **LD_CFP (Floodlight Pro)** routed to WebRTC via AWS KVS.
- **OG cameras (GW_GC1 / GC2)** now correctly classify as Gwell P2P
	even when the Wyze cloud reports an empty LAN IP.
- New `IsGwellP2P` registry flag distinguishes LAN-direct Gwell models
	(OG, Window Cam) from doorbell-lineage Gwell (Doorbell Pro / Duo).

### HA add-on UI

- **Manual LAN IPs** for Gwell cameras (under "Gwell Protocol
	Cameras → Manual LAN IPs"): list of `{mac, lan_ip}` entries that
	feed the new `GWELL_LAN_IPS` env var, applied at discovery time.
	Use this when the Wyze cloud doesn't report a LAN IP for `GW_DUO`
	or `GW_WC` and gwell-proxy can't lock LAN-direct.
- **Camera Model Registry overrides** (new section "Camera Model
	Registry → Model Overrides"): list of `{model, name, is_*}`
	entries that override or add rows in the bridge's model registry
	at startup via the new `MODEL_OVERRIDES` env var. Lets operators
	add a brand-new Wyze model code or flip routing flags on an
	existing one without rebuilding the bridge.

### Reliability

- **Pre-registered Gwell publish slots**: gwell-proxy's RTSP PUSH no
	longer races the runtime AddStream and gets dropped with a broken
	pipe; the slot is reserved in go2rtc's startup YAML.
- **gwell-proxy reconnect**: uses the cached P2P server endpoint on
	stream-error retries instead of re-running full discovery.
- **KVS signaling double-encode fix** (`FixKVSSignalingURL`): some
	Wyze cameras (observed on LD_CFP) return a SigV4-encoded URL with
	`%252F` instead of `%2F`; AWS KVS rejects with 403. Single-decode
	when the tell-tale `%25` is present.
- **WebRTC-streamer discovery branch**: `GetCameraList` skips the
	LAN-IP / P2P-ID checks for WebRTC-only models (LD_CFP doesn't
	report either) — MAC + Model is enough.
- Atomic state-file writes (write-to-temp + rename) under a write
	mutex; concurrent state-change goroutines no longer race the file.
- Wyze API auth-lifecycle observer wires failures + recoveries to the
	issues registry (`/metrics`, `/api/health`,
	`sensor.wyze_bridge_config_errors`).
- Chronic camera-error reporting: >10 consecutive failed connects on
	a camera posts a `camera/chronic/<name>` issue; cleared on next
	stream.
- MQTT publish backpressure: bounded waiter pool prevents goroutine
	leak when the broker is unreachable; loud-then-rate-limited drop
	log.
- Graceful ffmpeg recorder shutdown (SIGINT + `WaitDelay`) — last mp4
	segment finalizes cleanly instead of being SIGKILL-truncated.

### Architecture / quality

- Single `ModelSpec` registry replaces five hardcoded maps; adding a
	new camera is one row (or one Model Override entry above).
- `webui.NewServer` takes an `Options` struct (drops several Set*
	setters); `mqtt.NewClient` is ctx-first.
- `cmd/wyze-bridge/main.go`'s `wireCameraStateChanges` split into
	per-subsystem helpers.
- `issues.Registry` methods nil-safe (callers no longer guard).
- Typed `wyzeapi.GetCameraKVSConfig` replaces raw-map parsing.
- `/api/*` errors return JSON `{"error":"…"}` via `writeJSONError`.
- `mqtt.Client` + `webui.Server` propagate the bridge's signal-
	cancellable root context to fire-and-forget handler goroutines.
- Doorbell labels aligned with Wyze marketing names ("Wyze Video
	Doorbell Pro" / "Pro 2" / "Duo").
- `DOCS/GW_BE1_Research.md` captures pcap-based protocol notes.

### Observability & UX

- README "Issues registry" subsection explaining `config_errors`,
	active categories, and the three surfaces that show them.
- Actionable hints for known Wyze API response codes (1001 bad creds,
	1003 bad API key, 2001 token expired, 3019 MFA, …).
- Network-error classifier distinguishes DNS / timeout / `OpError`
	from generic transport failures; HTTP 5xx / 429 / 401-403 render
	with actionable text.
- `/metrics` page: per-section legend captions + hover tooltips on
	every column header and summary tile.
- DEVELOPER.md "Adding a new camera model" section.

### New env vars

- `GWELL_LAN_IPS=MAC=IP,MAC=IP` — pin LAN IPs for Gwell cameras the
	Wyze cloud doesn't report. HA UI feeds this from Gwell → Manual
	LAN IPs.
- `MODEL_OVERRIDES=MODEL:flag=v,flag=v;MODEL:...` — override or add
	model registry rows at startup. HA UI feeds this from Camera
	Model Registry → Model Overrides. Flags: `name`, `is_gwell`,
	`is_gwell_p2p`, `is_webrtc`, `is_pan`, `is_doorbell`.

### Tests

- Webui smoke coverage (prometheus, dashboard, metrics page+JSON,
	route table, HLS / WS proxy).
- `mqtt.Client` (constructor defaults, callback registration,
	`publishSem` saturation).
- `/api/*` actions (audio toggle, quality validation, record
	start/stop, `/api/discover` no-hook / GET-405 / with-hook, health
	degraded mode, KVS shim happy + reject).
- Model registry (`IsGwellP2P`, `IsWebRTCStreamer` matrix,
	`ApplyModelOverrides` parser, `FixKVSSignalingURL`,
	`gwellLanIPOverride`).
- New camera-classification tests for GW_WC, LD_CFP, GW_DUO.

### Docs

- `.env.dev.example` aligned with current env-var names.
- `DOCS/DESIGN.md` MQTT topic table synced.
- `DEVELOPER.md` release flow + Adding-a-camera-model.

### Credits

- PR #111 (Grady Neely): OG cameras (GW_GC1/GC2) classified as Gwell
	P2P even when the Wyze cloud returns an empty LAN IP.
- PR #116 (wlatic): GW_DUO + `GWELL_LAN_IPS` env var +
	pre-registered Gwell publish slots + gwell-proxy reconnect fix.
- PR #118 (Daniel Quick): GW_WC, LD_CFP, KVS double-encode fix,
	GW_DUO via WebRTC.

## 4.3.0

MQTT Phase 1 release focused on control parity improvements with the legacy bridge,
while documenting go2rtc-era control boundaries.

### Added

- MQTT stream control topics:
	- `{topic}/{cam}/state/set` (`start`/`stop`)
	- `{topic}/{cam}/power/set` (`on`/`off`/`restart`)
- MQTT power state publishing on `{topic}/{cam}/power`
- Cloud-backed MQTT property control mapping (write-only mirror):
	- `night_vision`, `irled`, `status_light`, `motion_detection`,
		`motion_tagging`, `bitrate`, `fps`, `hor_flip`, `ver_flip`
- Home Assistant discovery entities for Phase 1 controls:
	- stream switch, power switch, reboot button, snapshot button
	- IR/status light/motion detection/motion tagging switches
	- bitrate/fps number controls
	- horizontal/vertical flip switches
- MQTT capability and scope reference in `DOCS/MQTT_SPEC.md`

### Changed

- Night vision mapping aligned to cloud property semantics (`auto` => `3`)
- MQTT expectations now explicitly split into `Implemented`, `Phase 1`, and `Deferred`
	in the spec to clarify what requires direct TUTK control vs. cloud API fallback

### Notes

- Live camera property readback parity from the Python bridge remains deferred because
	go2rtc owns the active TUTK session and does not expose a Wyze property-control API.
- Pan/tilt K110xx command parity and full `{prop}/get` MQTT readback are out of scope
	for this phase.

## 4.2.2

Complete rewrite in Go. See [MIGRATION.md](https://github.com/IDisposable/docker-wyze-bridge/blob/main/MIGRATION.md) for
upgrade instructions.

### Added

- go2rtc-based streaming (pure Go TUTK P2P, no binary SDK)
- MFA/TOTP login support
- Server-Sent Events for real-time WebUI updates
- Structured JSON logging via zerolog
- Recording with configurable path templates and auto-pruning
- Sunrise/sunset snapshot scheduling
- Metrics endpoints

### Changed

- Docker image under 25 MB (was 200+ MB)
- WebUI completely redesigned (dark theme, grid layout, WebRTC player)
- State persistence via JSON (replaces pickle files)
- MQTT auto-detects Home Assistant Mosquitto broker

### Removed

- Python runtime and all Python dependencies
- Binary TUTK SDK (`.so` files)
- MediaMTX (replaced by go2rtc)
- FFmpeg
- Remote P2P streaming (LAN only; use VPN for remote access)
- `ON_DEMAND` setting (all cameras connect eagerly)
- `MTX_*` environment variables
- Per-camera STREAM_AUTH (global credentials only)
- Unraid template
