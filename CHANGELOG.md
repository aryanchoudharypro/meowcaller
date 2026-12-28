# Changelog

All notable changes to meowcaller, tracked per module. Format loosely follows
[Keep a Changelog](https://keepachangelog.com/). Each entry notes the module's
**validation state**: `scaffolded` (signatures + KAT test, bodies are TODO),
`implemented` (bodies written), or `KAT-verified` (its reference vector passes).

## [Unreleased]

### engine — ongoing calls and network health — `implemented`

- A group call we leave stays in `JoinableCalls` while others are in it. The roster the server sends right after we leave carries no `joinable="1"`, and we took that for the end of the call. A call placed 1:1 that grew into a group call never got listed at all: its `joinable="1"` is on the offer, or on the `<relay>` of the offer's ack.
- `JoinableCall.Others` lists who is in the call; coming back to a call we started has one of them as `Peer`, not ourselves.
- `OnNetworkHealth` goes by the relay pings alone, with the server's packed `net_health_*` limits and minimum times, as WA's engine does (wasm `xITnYFuHrtk` func 11468, 11678, 14087). Loss the others report in our audio no longer makes our own connection "poor": in one live call it did four times over a link with 6 ms round trips and no lost pings.
- Unit tests pass; NOT VALIDATED live.

### engine — group call cameras — `implemented`

- Turning a camera on in a group call that is already a video call sends `<video state="1">`. We sent the upgrade request (state 3) each time, which the server refuses with a 403 once the call is a video call (six times in one live call on 2026-12-28).
- Turning it off sends `<video state="6">`; we sent nothing, and the others kept an empty blurred tile instead of the profile picture. State 6 also goes out on every roster change of a video call while our camera is off, as WA's `broadcast_call_status` does (wasm `xITnYFuHrtk` func 12173, 13610; captured phones do the same).
- A participant's camera states count again after they leave and rejoin: their `transaction-id` starts over and was taken for an old one.
- Received group video goes through the reordering hold and is asked for again when lost, as in 1:1 calls. One swapped pair of packets used to cost every picture up to the next keyframe: 176 of 1,113 came out in the live call, all of them with its arrival order replayed through the hold.
- Unit tests pass; the sent states are NOT VALIDATED live.

### srtp — hop-by-hop WARP signature — `implemented`

- `HbhWarpSigner`: the HMAC-SHA256 a relay can ask for on packets that carry a WARP message, its key from `<hbh_key>` ("warp auth salt", "warp auth key"), and WA's rule for which packets get it (wasm `xITnYFuHrtk` func 11703, 11707, 11710, 13868). Nothing we send qualifies yet: we put no WARP messages on our packets and send no hop-by-hop FEC. With the bitmap at 2, as the server sends it, WA doesn't sign voice or video either.
- Expected values computed separately in Python; NOT VALIDATED live.

### engine — group relay latencies — `implemented`

- A cross-POP relay (`xtoken_id`) is reported to the others as 0 ms, as WA's engine does (wasm `xITnYFuHrtk` func 11722). We said nothing about it, and WA elects the relay the most participants reported (func 11718): a phone that joined on 2026-12-28 went to another relay than ours and nobody heard it.
- The group relay is elected from everyone's latencies by WA's rule (`find_best_relay`): most reports first, then the earlier relay unless a later one is over 200 ms better in total. Until everyone has reported, the allocation's first relay stands, as before.
- In a group call each latency of a participant is answered at most once, and not when our own report covers it. Two of our clients answered each other's answers without end, about 2,400 stanzas a minute each way.
- Unit tests pass; NOT VALIDATED live.

### engine, signaling — group calls we aren't in — `implemented`

- A call reminder is a `<reminder>` with `ts` in milliseconds, as the server sent it on 2026-12-28. Only `<group_call_reminder>` was read, so `OnCallReminder` never fired, for call links either.
- New `Client.RestoreJoinableCalls`: calls that were joinable when the app last ran, as WA Web loads its ongoing calls from its database.
- Unit tests pass; NOT VALIDATED live.

### signaling — group call heartbeat — `implemented`

- The heartbeat goes to the call's JID, as WA Web's `GROUP_CALL_JID` does. It was sent to the same text as a plain string, which the server never acknowledged: it ended every group call about 67 s in with `group_call_ended` (seen live twice on 2026-12-28).
- Unit tests pass; NOT VALIDATED live.

### engine, signaling — adding people to a call — `implemented`

- `Call.StopRinging` sends `<peer_state t><user state="cancel_offer" jid/></peer_state>` for a person, as WA Web does (wasm `xITnYFuHrtk` func 13599, 12363). `<cancel_offer>` is for bots only: naming a person in it made the server drop the connection with a 503 each time, and they kept ringing.
- `Call.StopRinging` returns once the server confirmed it, by its ack or a roster in which they aren't rung any more; otherwise `ErrStopRingingUnconfirmed` after 10 s, or `ErrParticipantAnswered`. New errors, longer call.
- The socket to an IPv4 relay is IPv4 only on Windows too, where it was dual-stack.
- The invitation that turns a 1:1 call into a group call names the device that answered. An accept carries no capability, so the last device to preaccept was named instead, and the server built the group with, say, the phone while the call was on a computer.
- Unit tests pass; NOT VALIDATED live.

### engine — offers a callee device can't decrypt — `implemented`

- The offer is sent again, sealed afresh, to a device that rejects it with reason "enc", also when media already runs. Media starts on the offer's ack, before any reject can come, so the "already answered" check by call phase skipped every retry and the call could not reach that person until they called first. Now only an accept or the end of the call stops it.
- Unit tests pass; NOT VALIDATED live.

### signaling — group relays — `implemented`

- A relay address in a group update that can't be read is skipped. It cost the whole update before: who is in the call and every other relay.

### engine, relay — keeping a call through drops — `implemented`

- A call that was connected keeps redialing for a minute instead of ending after the first redials, about 16 s without a connection. WA's engine only resets its relays there and gives up on its receive timeout (`check_for_unresponsive_relay`, wasm `42d4208f` func 10859; func 11434).
- A 1:1 peer who takes a phone call is quiet for as long as that lasts: it no longer starts a reconnect, nor ends the call after a minute. Coming back from it or from mute starts the silence count over.
- A failed read on a relay socket no longer ends the reading: on Windows one ICMP "unreachable" or a short network loss stopped all incoming media until the next redial.
- `OnPeerInterruption` says who it is, for group calls (signature change).
- A group call whose join could not be sent stays joinable, and the mute state of people who left is forgotten.
- Unit tests pass; NOT VALIDATED live.

### engine — calls while WhatsApp's connection is down — `implemented`

- Accepting, declining, hanging up or muting while the websocket is reconnecting is sent once it is back (30 s at most), as WA Web does; it got lost before, so the others kept ringing or kept showing the old state (`WAWebVoipSendSignalingXmpp`).
- Unmuting in that moment goes live at once. It stayed silent before, with the app showing the microphone on.
- `OnReady` and `OnEnd` also reach a listener that registers after the fact, so a call the server refuses right after placing it no longer stays on screen. An ended call no longer comes back to life when its relay answers late, and a call whose offer can't be sent leaves nothing behind.
- An error answer to an invite never ends the call it was for.
- An accept for our camera that comes after we turned it off again is ignored (`handle_video_state`), and taking someone's camera in a group call sends nothing, as WA's engine does.
- A relay with a negative token id is skipped instead of crashing the call.
- `VideoState.From` tells whose camera state it is, for group calls.
- Unit tests pass; NOT VALIDATED live.

### engine, rtp — asking again for lost packets — `implemented`

- Requests to the relay for lost packets carry sender SSRC 1 without the profile bit, as WA's engine rewrites them (`redirect_to_hbh_srtcp`). The relay ignored ours, so in a 1:1 call nothing lost came back once the relay had sent its first report. A 1:1 peer is asked directly as well.
- Lost audio is asked for in group calls too, for each participant (`generate_aud_nacks`).
- Someone who leaves a group call and comes back starts their numbers over: what was remembered of their old stream is forgotten. Their first packets were taken for late ones, up to 15 s of silence.
- Unit tests pass; NOT VALIDATED live.

### relay, session, engine — voice after someone joins, long calls — `implemented`

- Packets the relay hands on with a header length we had not seen before were dropped; the header's own length is used now (`wa_serialize_warp_message_s`, wasm `42d4208f` func 11008).
- Someone who joined a group call more than about 65 minutes after it began could not decrypt our audio: its rollover counter was past 0 and we never told them. As WA's engine does, our audio carries the counter for 4 s after each join (`set_send_attr_options`, func 11000).
- The other way round, joining a call that has run that long finds the counter of each sender, and a sender that starts its numbers over is followed.
- Unit tests pass; NOT VALIDATED live.

### engine, signaling — group calls: adding people, breaking voices — `implemented`

- An invite into a call that is a group already no longer carries each user's `state`; WA's engine writes it only when the invite turns a 1:1 call into a group (`make_and_cache_offer`, `add_user_child`). With it the server answered invites from two connected people and never one from three or more, so nobody rang. The invite also carries `group-jid` for a call bound to a group and the invitee's `<privacy>` token.
- An invite the server doesn't answer within 10 s goes to `OnInviteRefused` with the code `InviteUnanswered`, and a refusal that doesn't name its call is matched by stanza id.
- `ParticipantOpusPacketSink`: a sink that mixes a group call itself gets every participant's Opus packets, also ones out of order, for a jitter buffer each. The mixer here has a fixed 120 ms cushion and went silent whenever a packet was later than that.
- A mute state the server refuses for someone who just joined is sent once more a second later.
- Unit tests pass; NOT VALIDATED live.

### engine, rtp — round trip and missing reports — `implemented`

- `MediaStats.PeerRoundTripMs` and `PeerRoundTripSmoothedMs` give the round trip to the peer from its reports (LSR and DLSR), and `PeerReportsStalled` tells that reports which used to come stopped. An app needs them for WA's audio rules on a slow video call (`voip_settings` `rc_dyn`).
- Unit tests pass; NOT VALIDATED live.

### engine — ringing, answering and video state as WA Web does them — `implemented`

- An offer repeated for a call we already have, or for one that ended, was declined or was terminated before, no longer rings. The last 30 ended calls are remembered with their group transaction, so a newer group invite to the same call still rings (`message_buffer.cc`, wasm `42d4208f` func 12709).
- Offers ring until 90 s after they were placed, 45 s for a group call, also when they come from the offline queue on reconnect (`canCallOfferStillRing`). It was 30 s, and never for an offline offer.
- 1:1 offers with a silence reason that never rings (`privacy`, `scheduled`, `lightweight` and the like) don't ring, as group ones already did. `IsSilentOffer` tells an app which those are.
- A 1:1 offer without a key (`CallOffer.NoKey`) is left to the app's missed call log; whatsmeow declines it with `no-raw-e2e`.
- A linked device of ours that is only busy no longer stops the ringing here; our phone, or a plain decline, still does (`handle_accept_reject_for_callee`, func 12718).
- A 1:1 call that rings out sends the caller `<terminate reason="timeout">`.
- The 1:1 accept has no `<capability>`, and `<metadata>` only when the offer had it, with our own `test.bucket_id_list` instead of a fixed pair.
- `<video state>` stanzas are numbered with `transaction-id` when the server's settings ask for it, and one that is older than the last from the same person is dropped. One from another device of ours is ignored.
- A transport probe (type 3) is answered with type 9, and type 6 with type 7.
- `Client.SetIgnoreOffer` lets an app drop an offer before anything is sent for it, for calls in a restricted chat.
- `screened_elsewhere` counts as answered on another device.
- Unit tests pass; NOT VALIDATED live.

### engine — count the peer's video reports — `implemented`

- `MediaStats.PeerVideoReports` counts the peer's reports about our video, so an app can raise its video bitrate while reports stay clean. The loss percentage alone doesn't change then, and looks the same as no reports at all.
- Unit test passes; NOT VALIDATED live.

### engine — group keys and roster updates checked against WA's engine — `implemented`

- Someone added to a running call is heard: the ack to the invite lists them without a PID, and the group_update that adds it carries the same transaction number. The media roster dropped it as a repeat, so they never got a receiver. A repeat that changes no receiver is still dropped.
- A rekey request on an update that a newer roster overtook is answered when the update brings a newer relay, as `handle_group_update` (wasm `xITnYFuHrtk` func 13717) does. Before, nobody made that key.
- The group key is only resent (`enc_rekey_retry`) to the device a connected participant is in the call on (`wa_call_send_rekey_request`, func 12702). Before, any device that named the call got it, also after leaving.
- A group key is only taken from a connected participant (`handle_enc_rekey`, func 13635). One that comes before its roster waits for it and is checked then, so a key for a far-off transaction can no longer block the real ones.
- A repeated rekey request sends the key in use again instead of a second key for the same transaction; one older than the current key is skipped.
- People who left, declined or timed out no longer count toward the 32 participant limit.
- An invite to someone with only their phone leaves out `<destination>` (`make_and_cache_offer`, func 13735).
- Checked and left alone: the invite lists connected people only, as ours does, and WA's delayed send-key switch (`update_srtp_tx_delay`) defaults to off and is not in any voip_settings we have logged.
- Unit tests pass; NOT VALIDATED live.

### engine — only the answering device speaks for the callee — `implemented`

- Once a device of the callee answers our 1:1 call, everything from their other devices is ignored, as WA's engine does (wasm `xITnYFuHrtk` func 13712, "ignore message from non active device of peer"): terminate, reject, mute, video, transport and relay latency. Before, a Decline on the callee's still ringing phone hung up the call a linked device had answered, and so did a ring timeout that came before the first audio, or from a linked device when the phone had answered.
- Declining on one device now tells the others to stop ringing with `<terminate reason="rejected_elsewhere">`, and so does a terminate from the callee's phone (without a reason), as `caller_determine_callee_device_jid` (func 12624) does for an accept, a reject and a terminate alike. Before, only an accept did.
- A terminate from a linked device while the call still rings no longer ends it for the phone (`handle_terminate`, func 13707, "ignoring terminate from companion device").
- `<mute_v2>` no longer carries `broadcast="1"` after a device answered: byte 3519 of the call, which turns broadcasting off, means the callee device is determined. It had been sent to the devices just told to stop ringing.
- The accept dismissal itself was checked against WA's and is the same on the wire: one stanza to the user address with a `<destination>`, the phone written as a plain `user@lid` (`WAWapWriter.cpp`, func 4738). The log line now names the devices.
- Unit tests pass; NOT VALIDATED live.

### stun — allocate reports the network medium, not a participant count — `implemented`

- Attribute `0x805a` of the group Allocate is WhatsApp's network medium (wasm `rEjXwUYzMaj` func 11735), not the number of participants. We wrote the participant count, so with four or more others connected the relay refused every Allocate with error 456: people who joined after that could not hear us, and a move to another relay (as when a voice call turns into video for a screen share) left the call with no audio at all. It now always carries 2, the medium we announce in `<net>`. The captured two-participant KAT still matches; NOT VALIDATED live.
- "relay refused our allocation" now also logs the relay's own reason text (`ParseStunErrorReason`).

### engine — log the relay's answer to our allocation — `implemented`

- The media loop now logs the relay's allocate answer: "relay accepted our allocation" once, or "relay refused our allocation" with the STUN error code (up to 5 times; a cross-POP relay given the wrong token answers 452), and emits matching `stun` diag events. This tells apart a relay that refused us from one that stayed silent. Media and sink shutdown at hangup no longer log warnings (`media ended` and closed-socket sink errors are debug now). NOT VALIDATED live.

### engine — move off a group relay that never answers — `implemented`

- A group call whose relay leaves our allocation unanswered for 3 s (no allocate answer, pong, binding request or media) now moves to the allocation's next relay and sends the allocation there, going round again once every relay has had a turn, as WA's engine falls back from a relay that won't bind (`xpop_to_1pop_fallback_count`, bind retries). Seen live 2026-12-17: an invite call whose allocation listed a cross-POP (`xtoken_id`) relay first; we sat on it for the whole call and heard nobody. Endpoints now carry the xpop flag for logs. Unit tests pass; NOT VALIDATED live.

### engine — NACKs go hop by hop to the relay — `implemented`

- Once the relay's own RTCP has authenticated (so its keying is known), our audio and video NACKs are sealed under the paired send keying (uplink when the relay uses downlink, plain when it uses plain; 10-byte HMAC-SHA1 tag) and go to the relay, which resends from its cache, as WA sends them under `enable_hbh_nack_audio` / `enable_hbh_nack_video`. Until then they still go end to end to the peer. WA's P2P gates (`disable_hbh_nack_p2p_to_relay`, `hbh_nack_control_p2p`) don't apply: our media always runs through the relay. `use_hbh_rtt_for_audio_nacks` (retry timing from the relay RTT) is not used; retries stay at 100 ms. Unit test passes; NOT VALIDATED live.

### engine — rebuild relay RTCP keys on a new hbh_key — `implemented`

- The media loop keeps the relay's hop-by-hop SRTCP keys in `relayRTCPKeys` and checks the call's newest `<hbh_key>` (1:1 relay block or group allocation) every second; a different key rebuilds the keyings and forgets which one the relay used, as WA does under `enable_hbh_srtcp_reset_on_hbh_key_change`. Before, the keys derived when media started stayed for the whole call. Unit test passes; NOT VALIDATED live.

### engine — group calls key the relay's RTCP too — `implemented`

- `groupRelayData` now copies the group relay block's `<hbh_key>` into the relay data, so the relay's own RTCP in a group call is opened with its hop-by-hop keys; before, every relay RTCP packet of a group call failed authentication. Unit test passes; NOT VALIDATED live.

### srtp — relay (hop-by-hop) SRTCP keys follow WA only — `implemented`

- `HbhSrtcpReceiveCandidates` now derives only WA's split (salt bytes 0..14, key 14..30, per `copy_relay_info` / `derive_hbh_srtp_key`) and WA's pairs: receive "downlink hbh srtcp" with send "uplink hbh srtcp", or "hbh srtcp" both ways (`recreate_and_setup_hbh_srtcp`). Each candidate carries its `SendKeys`. The whatsapp-rust 16/14 split guesses are gone, and `srtp/hbh.go` (`DeriveHbhSrtpKeyUplink/Downlink`, `KeyingFromHbhKey*`, the unused hbh RTP helpers and their whatsapp-rust KAT) is deleted. Unit test passes; NOT VALIDATED live.

### engine — group roster self check and ringing upgrades — `implemented`

- "Are we connected" in a group roster now matches this device, not just our account: when the roster lists the account's devices in the call, ours must be among them, so our phone answering no longer counts as us (heartbeat, accept retry, mute recipients, lonely timer). A roster entry without devices still counts as us. Unit test passes; NOT VALIDATED live.
- An incoming group call still ringing (a 1:1 offer upgraded to a group call before it was answered, or a group offer whose relay and key came early) no longer starts media; Answer starts it, as WA holds such a call (`handle_pending_call_group_update`, `is_upgraded_group_call_before_connected`). Unit test passes; NOT VALIDATED live.

### engine — ask for lost audio and video again, keyframe on a freeze — `implemented`

- Gaps in the peer's audio and camera streams of a 1:1 call are asked for again with RTCP generic NACKs (e2e SRTCP, like our PLI), as WA's engine does under `enable_hbh_nack_audio` / `enable_hbh_nack_video`: first after a short reorder wait (20 ms audio, 10 ms video), then every 100 ms, at most 3 (audio) or 2 (video) times, at most `options.audio_nack_max_seq_req` (10) per request, and not past `rc.audio_nack_max_jb_delay` (700 ms) for audio. Audio is only asked for when the app takes Opus packets (`OpusPacketSink`): only its jitter buffer can play a late packet.
- The late-audio filter no longer throws away a packet we were missing: on an Opus stream going to an `OpusPacketSink` it is opened without decoding (`LateOpusPacket`) and handed to the sink.
- The camera stream waits 250 ms behind a gap instead of 100 ms while NACKs are on, so a resent packet can fill it.
- A keyframe is asked for when the peer's camera still sends but no whole frame came for `vid_rc.pli_freeze_timeout` (2500 ms), as WA's `pli_freeze_timeout`.
- New stats `AudioPacketsNacked`, `VideoPacketsNacked`, `AudioPacketsRecoveredLate`. Unit tests pass; NOT VALIDATED live (WA sends these hop by hop to the relay; ours go end to end, as our PLI does).

### rtp — generic NACK builder — `implemented`

- New `BuildGenericNACK` (PT 205 FMT 1, PID+BLP pairs); `ParseRtcpFeedback` now reads NACKs carrying WhatsApp's profile-extension bit in FMT; `InboundFec.HoldMs` overrides `FecHoldMs`. Round-trip test passes.

### engine — relay silence timeouts from the server — `implemented`

- The call shows reconnecting after `options.relay_unresponsive_timeout` (4000 ms in live settings) of relay silence and ends `options.relay_unresponsive_reset_timeout` (7500 ms) after the last redial finds nothing, instead of a fixed 5 s for both; absent settings keep 5 s. As WA's `check_for_unresponsive_relay` (wasm func 11468) rebinds after the first and resets the relay after the second. `signaling.VoipSettings` also reads `vid_rc.pli_freeze_timeout` and the NACK settings for the next changes. Unit tests pass; NOT VALIDATED live.

### video — frames carry their RTP timestamp — `implemented`

- `ParticipantVideoFrame.RTPTimestamp` is the access unit's 90 kHz RTP timestamp, so an app can hold pictures in line with the peer's audio the way WA Web's `WAWebVoipAVSyncController` does (whatSnap does it in its renderer).

### livecall — who removed us from a call — `implemented`

- New `Call.RemovedBy`: when a call ends with reason `user_removed`, the sender of that terminate, as WA Web's `handle_terminate` (wasm func 13707) passes the terminate's sender to `send_call_user_removed_event` (func 12986) as `remover_jid`, and WA Web names that person in "You have been removed from the call by {name}". Unit test passes; NOT VALIDATED live.

### engine — recheck joinable group calls with a lobby query — `implemented`

- New `Client.CheckOngoingCalls`: for each joinable group call it sends `<lobby query="1">`, as WA Web's `checkOngoingCalls` does after the offline queue drains and every 5 minutes (`wa_call_check_ongoing_call`, wasm func 12476, → `make_and_send_lobby_query`, func 13623; `serialize_lobby`, func 12352, writes the query flag). A refused query or an empty roster ends the joinable call; a roster refreshes its count. New `signaling.BuildGroupLobbyQuery`. Unit test passes; NOT VALIDATED live.

### engine — mute_v2 broadcast in 1:1 calls — `implemented`

- Our `<mute_v2>` in a 1:1 call carries `broadcast="1"` when the peer has more than one device in the call (the devices the offer rang), as WA Web's `set_should_broadcast_for_1to1` (wasm func 13615) sets the flag `serialize_mute_v2` (func 12391) writes: not a group call, and the peer's multi-device info count above 1. New `signaling.MarkMuteV2Broadcast`. Unit test passes; NOT VALIDATED live.

### signaling, engine — call time in milliseconds, also on the terminate — `implemented`

- A terminate for a connected call now carries `duration`, `audio_duration` and `video_duration`, as WA Web's `make_and_send_terminate_impl` (wasm func 13633) copies them from its call info and `serialize_terminate` (func 12332) writes each above 0. Sent on hang up and on a lost call.
- The values, and the `<duration>` stanza's, are milliseconds, not seconds: WA's call info holds `call_active_duration` in ms (`WAWebCallTimer` divides it by 1000) and `wa_call_get_call_info_internal` (func 12196) splits it into `video_duration` (capped at the whole) and `audio_duration` (the rest), which `end_call_no_msg_internal` (func 12467) sends unchanged. Audio time was the whole call before; it is now the part without video. `DurationParams` fields are now `AudioMs`/`VideoMs`.
- Unit tests pass; NOT VALIDATED live.

### engine — ended group call offers end the joinable call — `implemented`

- The whatsmeow fork (614fc4a) now passes an ended group call offer that carries `<terminate_hint>` on as `CallOffer{Ended: true}`, as WA Web's `preprocess_offer_for_ended_call` (wasm func 13712) updates the joinable call log from it. The engine never rings for it and drops the call from `JoinableCalls`. Unit test passes; NOT VALIDATED live.

### relay — relays dialed like WA Web (port 3480, IPv6, edgeray DTLS role) — `implemented`

- A DTLS relay is dialed on port 3480 first, the port WA Web's DataChannel transport uses in place of the relay block's own (`TRUE_WEB_CLIENT_RELAY_PORT`, unless justknob 1929 asks for the original port), then on the offered port as before. Each next target starts 1 s after the last unless a channel is already open; the first to open wins.
- 18-byte `<te2>` entries (IPv6:port) are kept on the IPv4 endpoint of the same relay and dialed after the IPv4 ones, as WA Web's `extractRelayConnectionMap` adds both. IPv6-only relays are still left out (the allocate names the relay by its IPv4 endpoint).
- `options.enable_edgeray_dtls_active_mode` in voip_settings makes us the DTLS server (WA Web sets the relay's SDP to `a=setup:active`), after an ICE binding request signed with the relay key (username: auth token, else token) so the relay knows where to send its ClientHello; the client role stays as the fallback. New `relay.ConnectRelayMediaContext` and `relay.WithDTLSServer`.
- Loopback tests: a fake active relay completes DTLS/SCTP against the server role; a silent relay gives up when the context ends. NOT VALIDATED live.

### signaling — preaccept without encopt — `implemented`

- `BuildPreaccept` no longer writes `<encopt keygen="2">`. WA Web's `serialize_preaccept` (wasm func 12328) writes audio, video, capability and screen info only; its encopt writer (func 12291) is called from the offer, accept and rekey serializers, never from the preaccept. Unit tests pass; NOT VALIDATED live.

### engine, signaling — group voice chats — `implemented`

- `StartVoiceChat(group)` starts a WhatsApp voice chat: a group-bound offer to the call whose `<group_info>` carries the member phash and only us (wasm `serialize_offer`, `is_group_phash_based_call`); the server tells members with silent `vc_init` offers. The phash is WA Web's `phashV1` (SHA-1 of the sorted LID user JIDs, ours included, first 6 bytes base64, `1:` prefix); it reproduced the phash of a real `vc_wave_all` offer from its group's member list.
- Silent offers (`vc_init`, `vc_wave`, `vc_wave_all`, `wave`) never ring and are listed as joinable with `JoinableCall.VoiceChat` and `Phash`, even without a joinable flag, while someone is in them. Waves are reported through `OnVoiceChatWave` (sender, group, reason, first wave), as WA's `VoiceChatWaveReceived` event.
- Joining a voice chat is the existing late accept; its media connects before the key epoch like a call-link call, and the starter hands out an epoch if no joiner's arrives.
- `WaveVoiceChat(call)` sends a lightweight `vc_wave_all` offer (assumed to go to the call and fan out by phash).
- A voice chat with only us in it ends through the group lonely timer, like any group call.
- Unit tests pass; NOT VALIDATED live.

### signaling/call_duration — zero durations left out — `implemented`

- `BuildDuration` now leaves `audio_duration` or `video_duration` out when it is 0, as WA Web's `serialize_duration` (wasm func 12416) does through its only-if-positive helper (func 12333). A voice call no longer reports `video_duration="0"`. Unit tests pass; NOT VALIDATED live.

### signaling — rejects carry count="0" — `implemented`

- `BuildReject` and `BuildRejectWithReason` now write `count="0"` on every `<reject>`, as WA Web's `serialize_reject` (wasm func 12330) does; it writes the enc retry count unconditionally and only an enc reject (sent by the whatsmeow fork) counts above 0. Unit tests pass; NOT VALIDATED live.

### signaling/call_link — refused joins carry the nack code — `implemented`

- A `link_join` ack with an `error` attribute now returns `CallLinkError{Code}` instead of a parse error, so apps can show WA Web's messages for 404, 427, 428 and 503 (`WAWebVoipNackHandlers`). Signaling test passes; NOT VALIDATED live.

### engine — offer goes out without enc when sealing the call key fails — `implemented`

- If encrypting the call key fails for any offered device, the offer is sent anyway with every `<enc>` removed (each `<to>` is kept), as WA Web's `encryptMsgCallKey` does. Each device answers with an enc reject and gets the key in the resent offer. Before, one bad session failed the whole call. The device identity is left out with the encs. Unit tests pass; NOT VALIDATED live.

### engine — peers with more than 5 devices ring on primaries only — `implemented`

- A 1:1 call and an Add participant invite now leave a peer's companion devices out when it has more than five, as WA Web's `WAWebVoipStartCall` does (`pe=5`, "too many devices, removing companions"). Unit test passes; NOT VALIDATED live.

### engine — offers queued 30 s or more are not rung — `implemented`

- The whatsmeow fork's `OfferExpired` now follows WA Web's `isFreshIncomingOffer`: an offer whose `<call>` `e` (seconds queued) is 30 or more is not rung and is logged as missed, direct or group. The wasm's 90 s / 45 s expiry sits behind that JS gate and was never reached on WA Web. An `e` shaped like a Unix timestamp never counts as an age. Needs whatsmeow fork ce807e1.

### engine — media that stops on its own ends the call — `implemented`

- When the media loop returns an error that no hangup, reject or terminate caused (media startup failed after the relay connected, or the loop ended), the call is ended with `connection_lost` and the peer gets the `media_rx_timeout` terminate, as when reconnecting gives up. Before, the call stayed open with no media while the peer showed it reconnecting. A call already ended or replaced under the same ID is left alone. Unit tests pass; NOT VALIDATED live.
- The waiting-room heartbeat now goes every 10 s, WA's `heartbeat_interval_s` default, instead of 15 s.

### engine — accept from a phone-number JID — `implemented`

- When the callee's accept names its sender in another identity space than the devices we rang (a phone-number JID for a LID offer), no sibling device is sent `accepted_elsewhere`. Before, every rung device matched as a sibling, the answering one included, which could end the call it had just accepted (whatsapp-rust canonicalizes through the LID/PN alias before the same comparison). Unit test passes; NOT VALIDATED live.

### signaling/group — video group calls accepted with video — `implemented`

- Answering a group call, re-sending that accept, and joining an ongoing call now put the `<video>` child in the accept when the call is a video call. It was always audio-only; against real devices the server ends an audio-only join of a video call about 0.4 s later (whatsapp-rust `build_active_group_accept` takes the same video flag). Signaling test checks both shapes; NOT VALIDATED live.

### engine — video sender keeps sending deltas after a PLI and sheds frames when the relay is congested — `implemented`

- A peer PLI/FIR now only asks our video source for an IDR (OnVideoKeyframeRequest / OnScreenKeyframeRequest). It no longer drops every delta until that IDR arrives: phones send PLIs several times a minute on a clean path, so our video froze for up to a GOP each time. The gate stays for breaks on our side (video start, leaving the upgrade gate). Unit test passes; NOT VALIDATED live.
- While the relay channel's send buffer holds more than 15000 bytes (the server's `voip_settings.vid_rc.sctp_buffer_high_threshold_bytes`), a video access unit not yet started is dropped whole, the sender waits for an IDR and asks the source for one once per congestion. With the fanout, the elected relay's backlog counts, or the smallest when none is elected. Unit test passes; NOT VALIDATED live.

### relay/engine — unordered relay media channel like WA Web — `implemented`

- The 1:1 relay DataChannel now opens unordered with no retransmissions, as WA Web does (`WAWebVoipRelayConnectionUtils`: `{negotiated: true, id: 0, ordered: false, maxRetransmits: 0}`). It used to be pion's default, reliable and ordered, so one lost packet held up all media behind it while SCTP retransmitted. The reliability is set on the SCTP stream before the channel is made, since pion only commits the channel type after a DCEP ACK a pre-negotiated channel never gets. `RelayMediaChannel.BufferedAmount` exposes the send backlog. Unit test passes; NOT VALIDATED live.
- Audio RTP older than (or equal to) the newest decoded packet of its stream is dropped before decoding, so a reordered packet never runs the decoder backwards. A packet more than 256 behind is taken as a restarted stream. Unit test passes; NOT VALIDATED live.

### engine — joining a group call already going on opens with a lobby — `implemented`

- JoinOngoingCall now sends `<lobby call-id call-creator/>` to the call first, as WA's engine does for a join (`join_ongoing_call_internal` builds an offer_for_join; `handle_offer` sends `make_and_send_lobby_msg` for it), waits up to 3 s for the server's lobby ack (its group_info roster is applied like an offer ack's), then sends the accept as before. A refused or unanswered lobby still goes on to the accept. Unit test passes; NOT VALIDATED live.

### engine — offers a callee device could not decrypt — `implemented`

- When a callee device answers our 1:1 offer with `<reject reason="enc" count><registration/>` (it could not decrypt the call key), its Signal session is dropped if its registration id changed, and the offer is rebuilt for that device alone with the key sealed again and the enc `count` it asked for. Only while nobody has answered, only for a device the offer went to, only for a newer count, up to 5, as WA's `handle_reject` / `rebuild_and_send_retry_offer` and WA Web's `resendOfferOnDecryptionFailure` do. Before, that device stayed silent for the whole call. Unit test passes for the checks; NOT VALIDATED live.

### engine — group key switches without dropped audio — `implemented`

- After a rekey the keys it replaced still open RTP and SRTCP for 5 seconds, as WA's engine keeps the replaced SRTP context and retries a packet that fails authentication with it (`copy_srtp_old_context`, `srtp_rtp_cb` "Failed to unprotect with old key", window `transport_srtp.old_key_valid_threshold`, which the server sends as 5000 and the wasm caps at 5000 ms). Before, every packet still in flight, and every packet from someone who took the new key a moment after us, was dropped at each join or leave. Unit test passes; NOT VALIDATED live.
- A participant whose audio we can't open with the current key for about 50 packets is sent the epoch once, whatever key it is on. Before, only a sender on the one key before the current one was noticed, so after two quick rekeys (a second person added right after the first) the original 1:1 peer stayed on the 1:1 key, two back, and was never sent the epoch. Unit test passes; NOT VALIDATED live.
- A group key that arrives while the call is still 1:1 for us (the person who added someone keyed the group before its group update reached us) is kept and installed when the call becomes a group call, as WA's engine caches an early `enc_rekey`. Before, it was decrypted and thrown away, and we heard nobody until someone resent it. Unit test passes; NOT VALIDATED live.

### engine — terminates and lonely group calls like WA's call engine — `implemented`

- In a group call we are in, a terminate no longer ends the call when WA's engine would drop it: a transaction-id older than the roster (`Ignoring out-of-order terminate for group call`), a one-to-one terminate with no transaction-id from someone other than the call (`Ignoring one-to-one terminate in group call`), or a joinable terminate while we are connected (`handle_terminate: ignoring joinable terminate`), unless it says another of our devices took the call. It is acked with `type="terminate"` and the call goes on. Unit test passes; NOT VALIDATED live.
- In an answered 1:1 call, a terminate from a device of the peer other than the one in the call is ignored (`ignore message from non active device of peer`), only when both are device addresses of the same account. Unit test passes; NOT VALIDATED live.
- A group call we are connected in with nobody else connected for 5 minutes is left (OnEnd reason `lonely_timeout`), as WA's connected lonely state timer (defaults 30 s + 270 s) and WA Web's `handleLonelyStateTimeout` do. Unit test passes; NOT VALIDATED live.

### engine — call stanza handling checked against WA Web and its VoIP wasm — `implemented`

- An `enc_rekey` is no longer acked. Like WA Web (`WAWebHandleVoipCall`), it is answered with `<receipt><enc_rekey call-id call-creator/></receipt>`, or with the `enc_rekey_retry` receipt when the key could not be decrypted and a retry is still allowed. Unit test passes; NOT VALIDATED live.
- An offer the server held past WA's expiry (the `<call>` `e` attribute: 90 s, or 45 s for a group call, as in the wasm's `wa_call_is_offer_expired`) is not rung; it is handled like an offer replayed from the offline queue. Needs the whatsmeow fork's `BasicCallMeta.Queued`.
- When a 1:1 call with our video upgrade still waiting for the peer becomes a group call, the wait is dropped and the group is asked for our video (state 3 to the call), as a group StartVideo does. Unit test passes; NOT VALIDATED live.
- A group key epoch now also goes to a connected participant whose pid has not arrived yet (to each device listed for them), since WA's engine keys every connected participant at once (`make_and_send_rekey_msgs`) and never waits for pids. A participant with a pid still gets it only on that device. Unit test passes; NOT VALIDATED live.

### engine — group roster and invite logging — `implemented`

- Each group update now logs its roster (participant, state, device:pid) when installed, and a group update dropped as stale logs its transaction-id against the one held. Adding or re-ringing someone logs the invite offer with the target and roster size. A report of someone added to a group call who never showed in the participant list could not be traced: nothing on the debug level said what rosters arrived or whether the invite left.

### engine — group relay latencies and missed epochs — `implemented`

- On each group relay block (a new relay transaction, or someone newly connected) we now tell every connected participant our latency to each relay of the block, one `relaylatency` per relay with the server's `c2r_rtt` and the block's `transaction-id`, as WA's engine does (`send_or_enqueue_relay_latency`, `serialize_relay_latency`). Phones elect the group relay from everyone's reports (`set_remote_relay_latencies`, `find_best_relay`); with no report from us, the one phone left after someone hung up kept its old relay, which was not in the new block, and nothing reached either side.
- A participant whose audio is still on the keys from before the current epoch after about three seconds (50 packets) is sent the epoch once. WA ignores an `enc_rekey` that reaches it while the call is still 1:1 for it (`handle_enc_rekey`), so the original peer of a 1:1 call that grew into a group call kept sending on the 1:1 keys and nobody heard it. Unit tests pass; NOT VALIDATED live.

### engine — ring timeouts like WA Web — `implemented`

- An incoming call that is still ringing after 60 s ends here as missed (reason `timeout`), as WA Web's callee ringing timeout does; nothing is sent. Before, a call whose caller had given up kept ringing until someone touched it, and answering it then did nothing.
- A call we place now rings for the server's `caller_timeout` (voip_settings `options.caller_timeout`, 90 s when absent, as in WA Web) instead of a fixed 60 s.
- Hanging up or timing out a 1:1 call nobody answered sends the terminate to every device the offer rang (wasm `fanout_terminate_if_peer_is_md`), so the callee's linked devices stop ringing too. Lifecycle tests pass; NOT VALIDATED live.

### engine — group stanzas to the in-call device — `implemented`

- A mute request, our mute state and the transport notice for one group call participant now go to the device they are in the call on (the roster device with a pid), not their bare user JID, which only reached their phone when they had answered on a linked device. Unit test passes; NOT VALIDATED live.

### engine — later accepts and refused invites — `implemented`

- Once one of the peer's devices answered, an accept from another of their devices is ignored (wasm `handle_accept`: "ignore later accept"); before, it moved the call's peer and rekeyed media to that device.
- An error ack to the offer that invites someone into a call that is already up no longer ends the call (wasm `handle_offer_nack` resets that person's invite state). `Call.OnInviteRefused` reports it. Lifecycle tests pass; NOT VALIDATED live.

### engine — answering device after late preaccepts — `implemented`

- A preaccept that arrives after the peer answered (another of their devices, often the phone) no longer replaces the answering device or its platform. We list that device for the peer when adding someone to a 1:1 call, and the server builds the group roster from it; with the phone listed instead, the person who answered on a companion device was cut out of the group media. Lifecycle test passes; NOT VALIDATED live.

### engine — xpop group relays — `implemented`

- A group relay `te2` that carries `xtoken_id` instead of `token_id` (wasm `fill_relay_info`, "xpop relay") now uses that index into the `<token>` list; before, it fell back to token 0, so the allocation on that relay used another relay's token and media from people on it never arrived. relaylatency answers also endorse relays from the group relay list. Parser test passes; NOT VALIDATED live.

### signaling — call link approval toggle — `implemented`

- `Client.SetCallLinkApproval` sends WA Web's `<call to=call><waiting_room_toggle enabled link-token media/></call>` (`WASmaxVoipWaitingRoomToggleCallLinkRPC`), the way WA Web's call link popup turns "approve new participants" on or off before a call. This is what WA Web uses to edit a link; it never sends the wasm's `link_edit`. Builder/ack test passes; NOT VALIDATED live.

### engine — stop ringing — `implemented`

- `Call.StopRinging` sends `<cancel_offer call-id call-creator><participant jid/></cancel_offer>` (wasm `serialize_cancel_offer`, same shape as `serialize_remove`) to stop ringing an invited group call member. Builder test passes; NOT VALIDATED live.

### engine — call reminders — `implemented`

- `Client.OnCallReminder` / `CallReminder`: parses the server's `<group_call_reminder>` (wasm `deserialize_group_call_reminder`: call-id, call-creator, ts, type, `waiting_room`, `group_info`) with WA's seven reminder types (`link_creator_call_started` … `link_creator_waiting_room_multiple_joined`), link token, members and waiting users, like WA Web's `parseGroupCallReminderData`. Parser test passes; NOT VALIDATED live.

### engine — duration stanza — `implemented`

- A connected 1:1 call now sends `<duration call-id call-creator type="1x1" peer audio_duration video_duration>` to the call server when it ends (wasm `make_and_send_duration_msg` / `serialize_duration`, target `call`). Seconds is an ASSUMPTION. Builder test passes; NOT VALIDATED live.

### signaling — leave a waiting room — `implemented`

- `BuildWaitingRoomLeave`: `<waiting_room_leave call-id call-creator/>` (wasm `serialize_waiting_room_leave`). Hanging up while still in a link call's waiting room now sends it instead of `<terminate>`. Builder test passes; NOT VALIDATED live.

### p2p — native P2P key confirmed — `planned`

- Datasheet: the P2P key is read from wasm func 740 (the HKDF callback behind `derive_e2e_keys`): bytes [30:46] of the 46-byte HKDF output whose [0:30] is the SRTP key. No longer an assumption.

### p2p — native P2P — `scaffolded`

- `p2p/native.go`: `NativeKey`, `IsNativePeerMsg`, `BuildNativeBind`, `VerifyNativeBind`, `DialNative` / `NativeConn` envelopes with stub bodies and suggestions from `datasheets/native-p2p.md`. KAT skipped: no vector.

### p2p — native P2P datasheet — `planned`

- `datasheets/native-p2p.md`: WA's native direct path read from the VoIP wasm (two STUN modes, the `0x74616877` peer cookie, the legacy bind builder keyed with the 16-byte P2P key). No vector; pin `UNMAPPED`.

### engine — log peer transports — `implemented`

- Each peer `<transport>` that is not type 13 is logged at debug level with its type, `p2p-cand-round` and `<te>` count, so a live call shows whether phones send P2P candidates.

### engine — try the web P2P path beside the relays — `implemented`

- A 1:1 call now starts `p2p.Dial` next to its relays when `p2p.Allowed` says so: Protect IP off (`Client.SetProtectIP`), the server's `options.disable_p2p` off and `options.enable_web_p2p` on, and for an incoming call a caller who is a contact (`Client.SetCallerIsContact`). Our type 13 transports go to the peer; theirs are applied (a peer ICE restart closes the direct path). Once open, packets are also sent over the direct path and what it delivers joins the relays' inbound stream. Relays stay up throughout. Every server blob seen so far has `disable_p2p=1` and no `enable_web_p2p`, so this does not run today. NOT VALIDATED live; which bytes WA sends over the direct path is an assumption (the same as over the relay).

### p2p — web P2P connection — `implemented`

- `p2p.Dial` / `Conn`: ICE through `pion/ice` (UDP host + server-reflexive; STUN = up to 10 relay addresses + `edge-stun.facebook.com:3478`; caller controlling), DTLS with WA Web's roles (client only as caller toward a web peer) checked against the signalled sha-256 fingerprint, SCTP, and the negotiated id-0 `wa-web-p2p` channel (unordered, no retransmits, like WA's `BASE_DATA_CHANNEL_OPTIONS`). Sends our credentials at once and each candidate as found; buffers up to 20 remote candidates; a new remote ufrag returns `ErrPeerRestart`; 30 s connect timeout. Loopback test passes; NOT VALIDATED live. Not wired into the engine yet.

### p2p — P2P gate — `implemented`

- `p2p.Allowed`: no P2P for a group call, with Protect IP on (`disallow_all_p2p`), when the server sends `disable_p2p` or no `enable_web_p2p`, or for a callee whose caller is not a contact (WA's `initP2PConnectionIfEnabled` + `is_p2p_disabled`). Table test; `Dial` and the connection are still stubs.

### signaling — web P2P type 13 transport — `implemented`

- `BuildWebP2PTransport` / `ParseWebP2PTransport` write and read `<transport transport-message-type="13">` in the WA wasm serializer's layout (ice-ufrag/ice-pwd attrs, `<te priority>` per candidate, `<net>`, `<certificate>`). Unit round-trip tests only; NOT VALIDATED against a real exchange.

### p2p — web peer-to-peer call path — `scaffolded`

- Datasheet `datasheets/web-p2p.md`: WA Web's direct path (ICE, DTLS, `wa-web-p2p` SCTP channel, `<transport transport-message-type="13">` with ice-ufrag/ice-pwd, `<te>` candidates and `<certificate>`), gated on Protect IP being off and the server's call settings. Reference pin UNMAPPED (whatsapp-rust has no web P2P); no vector yet. Scaffolded: `signaling.BuildWebP2PTransport`/`ParseWebP2PTransport` and package `p2p` (`Allowed`, `Dial`, `Conn`), bodies are stubs; KATs skipped (no vector).

### signaling/engine — group relaylatency answers carry the relay transaction — `implemented`

- Phones' group-call `<relaylatency>` carries `transaction-id` (the group relay transaction), and WA's `serialize_relay_latency` writes it on every answer. Ours had none, so a phone may not count our answer for the group relay election. The answer now copies the probe's `transaction-id`; 1:1 answers are unchanged. Untested live.

### engine — say which key a failing group participant is on — `implemented`

- After a tester added a third person to a 1:1 call, the original peer's audio failed authentication for as long as the call stayed a group call. The first failure per participant per key epoch now logs whether the packet matches the receive keys the last rekey replaced (`matches_previous_keys`). Those keys never authenticate media; they only diagnose. Diagnostic only.

### engine — tell each group participant our network — `implemented`

- Phones send every participant they connect to in a group call a `<transport transport-message-type="4">` with their `<net medium>`, which the peer's bandwidth estimate reads; we sent none. We now send it alongside our mute state as each participant connects. Unit tests only; NOT VALIDATED live.

### engine — camera on/off in a group call the WA way — `implemented`

- In a group call we turned video on with the 1:1 upgrade (state 11, `voip_settings="video"`), which the server ignored, and off with state 0, which it refused with a 403. WA's engine (`call_video_request_upgrade` / `call_video_downgrade`) sends the plain upgrade request (state 3) in a group call and turns its own video on straight away, and sends no stanza at all when video goes off. We now do the same. Unit tests only; NOT VALIDATED live.

### engine — a refused video state no longer ends the call; left group calls stay joinable — `implemented`

- A tester's group call ended for them alone when the server answered `<video state="0">` with a 403 ack: every error ack tore the call down. Only an error ack to the offer, accept or preaccept ends the call now; any other refused stanza is logged and the call goes on, as WA's per-type ack handlers do. A left group call was also never offered to rejoin, because `joinable="1"` comes only on the offer and its ack and each later roster cleared it; it now carries over. Unit tests only; NOT VALIDATED live.

### engine — follow the phone to an FNA relay in a group call — `implemented`

- When a three-person group call dropped to two, the server's new relay list put an FNA relay (`fdel1c03`) first. The phone moved there, but group relay selection skipped FNA relays, so we moved to `del2c01` and heard nothing from then on. FNA relays are now usable for a group allocation like any other, so we land on the same first-listed relay as the phone. Unit tests only; NOT VALIDATED live.

### engine — tell each group participant our mute state — `implemented`

- In a tester's group call the person who joined after us heard the others but never us. The phones send `mute_v2` to every participant whose audio stream they set up (WA's `create_and_connect_audio_stream_for_participant` -> `wa_system_make_and_send_mute_v2_msg`), and re-send it whenever someone new connects; we sent none. We now send our mute state to each participant as they connect, and a mute toggle in a group call goes to each connected participant instead of `<call-id>@call`. Unit tests only; NOT VALIDATED live.

### engine — group mute requests like WA — `implemented`

- Each group participant's `mute_v2` is now tracked (`Call.ParticipantMuted`, `Call.OnParticipantMuteState`); one from our own other device is ignored, as WA's `handle_mute_v2` does. `RequestPeerMute` refuses, like WA's 70020, a participant who is already muted (`ErrPeerAlreadyMuted`) or was asked less than 10 s ago and hasn't answered (`ErrMuteRequestPending`). Unit tests only; NOT VALIDATED live.

### engine — codec from the group call ack — `implemented`

- A group call we place or join now takes its codec from the `<voip_settings>` in the server's ack, so it starts on Opus or MLow as the server says instead of learning it from the first participant's packets. Unit tests only; NOT VALIDATED live.

### engine — Opus in group calls — `implemented`

- Group calls always sent MLow, even when the server's voip_settings say `use_mlow_codec_v1` is off and the participants send standard Opus on the shared payload type, so the others heard nothing (a tester: "my audio isn't going in group calls"). A group offer's voip_settings now pick the codec as a 1:1 call's do, and a participant seen sending standard Opus switches our send to Opus too. Unit tests only; NOT VALIDATED live.

### engine — retry the first relay connection — `implemented`

- When no relay is reachable at call start, the connection is tried again after 1, 2 and 3 s (a group call re-reads its newest allocation first), the way WA's engine retries relay binds. If every try fails the call ends with `connection_lost` and a `media_rx_timeout` terminate instead of sitting on connecting until the user leaves. Unit tests only; NOT VALIDATED live.

### engine — group calls on native relay blocks — `implemented`

- A group relay allocation whose `<te2>` records carry a `protocol` attribute (the native-transport block this client gets) is now dialed over plain UDP, as the 1:1 offer's block already was. Before, group calls always took the DTLS/SCTP DataChannel path: DTLS finished, the relay never answered SCTP INIT, and after 12 s the call gave up with "no relay reachable" while the app sat on connecting (a tester's logs, 2026-11-26: every group call failed this way, every 1:1 call worked). `GroupCallRelayEndpoint.HasProtocol` records the attribute. A relay dial that finishes after its timeout is now closed instead of left running.
- A `lightweight="1"` group offer with a `<silence>` child (e.g. `vc_wave_all`) is no longer preaccepted (the server answered 403 and a terminate); like WA's `preprocess_offer` ("sending missed call event for lightweight silent offer") it only becomes a joinable call when its roster allows.
- Unit tests only; NOT VALIDATED live.

### engine — the peer's downlink bandwidth — `implemented`

- A `<relaylatency><te dl_bw>` from the peer (WhatsApp sends one when the call's video starts) is kept as `MediaStats.PeerDownlinkBitrateBps`, for a video sender to start from, the way WhatsApp's sender seeds its bandwidth estimate (`wa_one_side_bwe_set_peer_initial_bandwidth`). Our own echoed relaylatency is ignored. Unit test only; NOT VALIDATED live.

### srtp — relay hop-by-hop RTCP keys — `implemented`

- WA Web's `copy_relay_info` keeps the decoded 30-byte `<hbh_key>` as a 14-byte master salt followed by a 16-byte master key, and `derive_hbh_srtp_key` runs the salt step over the first and the key step over the second. `HbhSrtcpReceiveCandidates` now tries that split first; the whatsapp-rust 16/14 split (under which no relay packet ever authenticated: 3143 rejected in one tester's logs) and its swap stay as fallbacks, 9 keyings in all. `srtp/hbh.go`'s KAT-pinned derivation is unchanged. NOT VALIDATED live: the log line "relay hop-by-hop RTCP authenticated" names the keying that worked.

### signaling — keypad tones (DTMF) for business calls — `implemented`

- `Call.SendDTMF` sends `<dtmf call-id call-creator tone>` (WA's `serialize_dtmf`) for one of 0-9, `*`, `#`. Like WhatsApp it only works on a call with a business on the Cloud API (`Call.BusinessAPICall`, WA Web's `isCapiCall`); `Call.PeerPlatform` keeps the platform the peer's offer, preaccept or accept reported. ASSUMPTION: that platform is spelled "capi". NOT VALIDATED live.

### engine — network health (poor connection) — `implemented`

- `Call.OnNetworkHealth` reports when the call's network turns poor or very poor and when it recovers, like WhatsApp's "Poor connection" banner. It is judged once a second from the relay's answers (0x0802) to our keepalive pings (lost pings over the last `net_health_ping_loss_sample_size` and their round trip), the audio the peer reports losing, and, on a 1:1 call, the peer's audio lost on the way to us while our pings are fine (`PeerSide`: their connection is the poor one). A worse verdict must hold 3 s, a better one 6 s. At most `net_health_max_sent_banner` poor turns are reported per call, and the first carries `SoundAlert` (`net_health_max_sound_alert_audio`, 1). Off when `enable_network_health_monitor` is off, and while reconnecting. Ping loss counts only once a relay has answered a ping.
- ASSUMPTION: the thresholds (20%/50% ping loss, 500 ms/1 s round trip, 15%/35% inbound loss, 20% reported loss) are ours; WA's packed `net_health_max_ping_*` values were not decoded.
- Unit tests only; NOT VALIDATED live.

### audio — answering NACKs for our audio — `implemented`

- Our last 64 protected audio packets (about four seconds) are kept by sequence number. A generic NACK for our audio SSRC, from the peer or the relay, is answered with the identical packets, each at most `options.max_rtp_audio_packet_resends` times (3 when absent; 3 in every blob of the user's logs). `MediaStats.AudioPacketsResent` counts them.
- We do not ask for the peer's lost audio: the receiving playout rebuilds a loss at once from the next packet's in-band FEC and concealment rather than waiting a round trip for a resend, which would add delay to every call.
- Unit tests only; NOT VALIDATED live.

### audio — DTX send — `implemented`

- When the server's `<voip_settings>` carry `rc.dtx` (every blob in the user's logs has `"1"`), `Call.DTX` reports it and a source implementing the new `AudioDTXListener` is told, so its Opus encoder runs with DTX on. A frame it encodes as DTX silence (at most two bytes) is not sent: the RTP timestamp moves on and the sequence number does not, which is what a shipped Android peer does. For the first `options.enable_additional_dtx_frames_at_call_start_ms` (3000 in the logs) every frame is still sent. `MediaStats.AudioFramesSkippedDTX` counts the skipped frames.
- Unit tests only; NOT VALIDATED live.

### audio — super-wideband (24/48 kHz) Opus — `implemented`

- When the server's `<voip_settings>` turn super-wideband on the way WA's engine requires (`options.enable_sampling_rate_overrides` plus non-zero `audio_init.driver_sampling_rate_max`, `conf_bridge.conf_bridge_sampling_rate` and `encode.sampling_rate`, or `audio_dev.force_swb`), the preaccept and accept advertise `<audio enc=opus rate=24000/48000>` next to 16000. An outgoing offer advertises what the last settings allowed. Without those settings nothing changes.
- The call runs the highest rate both sides advertised (WA's `handle_peer_audio_caps`); MLow and group calls stay at 16 kHz. `Call.AudioRate` reports it, and a source implementing the new `AudioRateListener` is told, so it can encode its Opus at that rate. PCM in and out stays 16 kHz.
- A peer whose audio RTP clock runs at 48 kHz (`enable_48khz_rtp_clock`) or 24 kHz has its timestamps rescaled to 16 kHz ticks once five packets in a row show it; only measured when super-wideband or the 48 kHz clock is on. Our own timestamps stay at 16 kHz.
- Unit tests only; never seen from the server yet, so NOT VALIDATED live.

### engine — call robustness against WhatsApp's stack — `implemented`

- Answering works again on standard-Opus calls. The accept carried `<voip_settings>` and a capability with the MLow bit cleared whenever the call was on Opus (whatsapp-rust #1050); now that a call without `use_mlow_codec_v1` is Opus, every answer did, and the server silently dropped it (no ack, not relayed), so the caller kept ringing. The accept is now always shaped like WhatsApp for Windows': the normal capability and no `<voip_settings>`.
- `<hbh_key>` arrives as 40 characters of base64 (30 bytes); `srtp.HbhKeyBytes` decodes it, so the relay's hop-by-hop RTCP keys are actually derived (they were skipped as the wrong length).
- The audio codec follows WA's engine instead of defaulting to MLow. Its NetEQ registers decoders by payload type: 120 is the negotiated codec ("opus", or "mlow-1" when `use_mlow_codec` is on), 121 "mlow-red-1", 122 "mlow-1" (separate MLow payload type, now `rtp.RtpPayloadTypeMlow`). `use_mlow_codec_v1` is on only for "true" or a non-zero number; missing it is Opus, because the engine's parser leaves the field off when the key is absent. Every call in the user's Nov 2026 logs lacked the key and the peer sent Opus, while meowcaller had chosen MLow. A call that negotiated Opus decodes 120 as Opus from its first packet; if ten packets in a row at the 60 ms step contradict Opus (MLow never matches there), they go to the MLow decoder instead.
- `rtp.InitialSequence` sets the first sequence number of new RTP streams (default 1, as before), so a test build can make the 16-bit sequence wrap seconds into a call; a test pins that our own audio authenticates across the wrap.
- Video goes only to the relay the peer's media currently arrives from (the relay the peer elected), not to every offered relay; with nothing heard lately it is still broadcast. Audio is still sent to every relay. WhatsApp's clients carry media over one elected relay (WA Web: `send_standalone_warp_pr_to_non_elected_relay`, `enable_implicit_relay_election_on_rx_pkts`); broadcasting a screen share tripled the uplink it needed.
- A large video frame is paced out in bursts of four packets over the first half of its duration instead of leaving in one burst, without holding the sender's lock across the pauses.
- The relay's own hop-by-hop RTCP is read. Its keys come from the relay block's `<hbh_key>` (now parsed for 1:1 calls too) through WA Web's `derive_hbh_srtp_key` labels, read out of the voip wasm (`srtp.HbhSrtcpReceiveCandidates`); which of the derived keyings the relay uses is not yet known, so each is tried and the first to authenticate is kept and logged ("relay hop-by-hop RTCP authenticated", then "relay RTCP" with the packet types). Until now every such packet failed authentication; the unexplained 30-byte ones are exactly the size of a protected one-entry NACK.
- NACKs (from the relay or the peer) for our video are answered with the identical packets from a 512-packet history. REMB sets `MediaStats.RelayEstimatedBitrateBps`; reception reports about our video set `PeerReportedVideoLossPercent`. `MediaStats` also gains `RelayRTCPReceived`, `RelayRTCPRejected` and `VideoPacketsResent`. NOT VALIDATED against a live relay.
- A peer sending standard Opus in 120 ms packets (two 60 ms SILK frames, TOC 0x59-0x5b) is now recognised. WhatsApp's phones do this in video calls; the codec probe only took the 60 ms step as evidence, so every packet went to the MLow decoder and the call had no incoming audio. A 120 ms step counts once the MLow decoder has refused three packets in a row, since MLow reads those TOCs as 120 ms too.
- A packet that trips one of libopus's compiled-in assertions now costs that packet instead of panicking the call; the decoder is replaced. The port trips one on the first decode of every process.
- Video of a 1:1 call no longer asks the peer for a keyframe at the first lost packet. Packets behind a sequence gap wait up to 100 ms for the missing one to arrive late or to be rebuilt from the peer's FlexFEC repair packets (payload type 103, one lost packet per repair packet); only a gap given up on costs a keyframe request. Group calls and screen shares are unchanged.
- The audio WhatsApp carries inside its video and repair packets (header extension element 7) is split off before the video is assembled and played, where it used to be fed to the H.264 depacketizer. Audio that rode a video packet rebuilt from a repair packet is played too, unless the stream has moved past it.
- `MediaStats` gains `CarriedAudioFrames` and the video repair counters (`VideoRepairsReceived`, `VideoPacketsRecovered`, `VideoGapsSkipped`, `VideoPacketsSkipped`, `VideoPacketsLate`, `VideoParityMismatched`, `VideoRecoveredRejected`).
- A ringing 1:1 call that the caller turns into a group call (Add participant) no longer stays unanswered after Accept. Like WA Web, the group `<accept>` is sent again to `<call-id>@call` when a committed roster still lists us as not connected after we answered (at most 3 times per call).
- Peer RTCP reception reports are parsed; `MediaStats.PeerReportedLossPercent` is the smoothed share of our audio the peer lost, for a sender to feed its encoder.
- A hole left by a lost packet is bridged with faded repeated audio instead of silence.
- One invitee rejecting an outgoing group call no longer ends it for everyone.
- An unanswered outgoing 1:1 call is ended as `timeout` after `CallerRingTimeout` (60 s).
- Standard Opus audio is decoded with libopus (cgo-free port): a lost packet is recovered from the next packet's in-band FEC, longer losses are concealed.
- `interruption`, `flowcontrol` and `peer_state` call stanzas are acknowledged; `OnPeerInterruption` and `OnPeerBatteryLow` report the peer being on a phone call or low on battery.
- An offer carrying `terminate_hint` is a notice of an ended call and no longer rings.

### engine — answering and declining calls — `implemented`

- The offered relays are dialed at once instead of one after another. Media
  starts when the preferred relay is up, or 1 s after another relay is up
  if the preferred one is still connecting, and the others join the fanout
  as they connect. A relay whose DTLS
  finished but whose SCTP never did held an answered call on "connecting"
  for its whole 12 s timeout before the next relay was tried.
- `Call.Answer` acts only once. Every press used to send another `<accept>`,
  and the server's 500 error ack to a repeat ended the call. WA Web takes
  only the first press of Accept or Decline.
- `Call.Reject` on a call already answered ends it with `<terminate>`, as WA
  Web's end-call button does, instead of declining a call that was accepted.
- `NewClient` sets whatsmeow's `ExternalCallSignaling`, so the fork no longer
  sends a second `<preaccept>` and a second, unfiltered set of relaylatency
  replies next to the engine's own.
- Unit tests in `engine_answer_once_test.go`. Relay dialing not yet tried live.

### engine — calls missed while offline — `implemented`

- An offer the server replays from the offline queue (whatsmeow's
  `CallOffer.Offline`, WA Web's `offerReceivedWhileOffline`) no longer rings.
  The old check read an `e` attribute off the `<offer>` as elapsed seconds,
  but `e` is a timestamp on the `<call>`, so it never fired.
- A group call missed that way is joinable if its offer says it is open to
  latecomers and someone is connected. The first terminate after it only
  ends its ringing, as for a group call missed live; a later one, or
  `group_call_ended`/`accepted_elsewhere`, ends it.
- Unit tests in `engine_group_join_test.go`. Not yet tried live.

### engine/signaling — mute or remove someone in a group call — `implemented`

- `Call.RequestPeerMute` sends WA's mute request, a `<mute_v2>` carrying
  `request-state="1"` instead of `mute-state`, to that participant (WA's
  wa_call_request_peer_mute_in_group_call; deserialize_mute_v2 takes exactly
  one of the two attributes).
- `Call.RemoveParticipant` sends `<remove_user jid>` to `<call-id>@call`
  (serialize_remove_user). Like WA Web, only the creator of a call-link call
  or one of its waiting-room admins may remove people;
  `Call.CanRemoveParticipants` says whether we can.
- A mute request to us in a group call now mutes us, announces it with our
  own `<mute_v2 mute-state="1">` and fires `Call.OnMuteRequested`. Before, it
  was read as the peer's own mute state. Requests in 1:1 calls and from our
  own devices are ignored, as in WA.
- Unit tests cover the stanzas and obeying a request. Not yet tried on a real
  call: where WA addresses the request (the participant's user JID) is read
  from the wasm's call path, not a capture.

### engine — join an ongoing group call — `implemented`

- A group call we missed, declined or left while others stayed is now kept
  as joinable (`Client.JoinableCalls`, `Client.OnJoinableCalls`) until a
  terminate without `joinable="1"`, a roster with nobody connected, or three
  hours without news. `Client.JoinOngoingCall` joins one the way WA's VoIP
  engine does (join_ongoing_call builds the offer locally and then
  join_and_accept accepts it, with no new offer on the wire): it sends the
  late group `<accept>` to `<call-id>@call` and lets the server's roster,
  relay and a participant's `enc_rekey` bring media up. A join with no roster
  within 20 s ends as `CallEndJoinFailed`.
- Validated by the `engine_group_join_test.go` unit tests. Not yet tried on a
  live call; which terminates a joinable call gets from the server is
  inferred from the wasm's "joinable terminate" handling.

### engine/signaling — group call key retry (enc_rekey_retry) — `implemented`

- A group call participant that can't decrypt our `enc_rekey` (a stale Signal
  session, a reinstalled phone) asks for it again with
  `<receipt type="enc_rekey_retry">` carrying the call id, a count and its
  registration id. We ignored it, so that person never got our key and heard
  nothing from us while everyone else did. Like WA Web's
  handleMessageRetryRequest, we now drop our session with that device if its
  registration id changed and resend the call's current epoch to it alone
  (up to WA's 5 retries).
- When we can't decrypt someone's `enc_rekey`, we now send that receipt
  ourselves instead of staying silent without a key.
- A requested fan-out skips a device it can't encrypt for instead of
  abandoning the whole rekey (whatsapp-rust does the same), and installs its
  epoch even with no other connected device.
- Validated by the `signaling` round-trip tests. The resent `enc` carries the
  requester's count, an assumption not confirmed on a live call.

### engine — reconnect a dropped call — `implemented`

- A call whose relay went quiet used to stop sending and hang. Like WA Web's
  VoIP engine, a call now watches its media: no relay packet for 5 s
  (`tp->relay_unresponsive_timeout`), or in a 1:1 call no RTP from an unmuted
  peer for 5 s (`mvp->media_rx_timeout_ms`), marks it reconnecting
  (`Call.OnReconnecting` / `Call.Reconnecting`, shown only once the call is
  active). A lost relay is redialed on the same path up to three times with
  WA Web's 1 s / 2 s / 3 s backoff (`MAX_SAME_PATH_RECONNECT_ATTEMPTS`). When
  that fails, or after 60 s of reconnecting (`tp->relay_data_timeout_ms`), the
  call is terminated with reason `media_rx_timeout` and ends with
  `CallEndConnectionLost`.
- The send loop, keepalive and STUN answers no longer end the media loop on a
  relay send error, and the fanout no longer closes itself when its last relay
  dies; the call's context closes it.
- Validated by the `TestConnectionWatch*` unit tests. The thresholds come from
  the wasm's parameter defaults; not yet checked on a live dropped call.

### engine — caller-side relaylatency and transport — `implemented`

- As the caller we sent neither `<relaylatency>` nor `<transport>`, and on some
  relay hosts the callee's RTP then never reached us (whatsapp-rust #1794,
  issue #1098). The offer ack's relay is now announced in a `<relaylatency>` to
  the callee devices the ack lists (latency from the relay's `c2r_rtt`, else
  40 ms), and the callee's `<accept>` is answered once with a `<transport>`
  (`p2p-cand-round=1`, `transport-message-type=1`) to the answering device.
  Both carry an `id` on the `<call>` wrapper, without which the server ignores
  them.
- Validated by `TestOfferAckSendsCallerRelayLatency` and
  `TestOutgoingAcceptSendsCallerTransportOnce`. Not yet checked on a live call
  from meowcaller.

### engine/signaling — group-bound call to a two-person group — `implemented`

- WhatsApp's own clients call a two-person group as a group call bound to its
  JID, ringing the one other member (whatsapp-rust #1772, live-tested there
  against an iPhone). `GroupCallByID` and a group-bound `GroupCallWithOptions`
  now need one remote member instead of two; an ad-hoc group call still needs
  two, since a call to one person is a 1:1 call.
- `signaling.GroupCallMinRemoteParticipants` holds the rule.
  `BuildInitialGroupOffer` takes self plus one remote participant when
  `GroupJID` is set.
- Validated by `TestGroupBoundOfferMayRingOneOtherMember`. Not yet placed from
  meowcaller against a real phone.

### engine/rtp — receive dual-stream (version 3) screen shares — `implemented`

- A version-3 sharer sends its screen as an auxiliary video stream next to the
  camera. Its SSRC is the video SSRC derivation with the identifier
  `<device>[_<layer>]_ss` (WA Web VoIP wasm `call_generate_ssrc_for_identifier`,
  func 12261; layers 0 and 1 are `ScreenShareVideoStream0/1`, StreamLayer 8/9).
  `rtp.DeriveWasmScreenShareSsrc` derives it; each participant receiver now
  authenticates both layers with their own SRTP replay state and the media loop
  assembles them per stream.
- New `Call.OnParticipantScreenFrame` delivers those access units
  (`ParticipantVideoFrame.ScreenShare` is set). They never reach `ReceiveVideo`
  or `OnParticipantVideoFrame`, which stay camera-only. `ScreenShareState`
  gains `DualStream()` (`Version >= 3`). Version 2 is unchanged.
- Validated by `TestParticipantReceiveRegistryAuthenticatesDualStreamScreenShare`
  and `TestScreenShareSsrcUsesTheScreenShareIdentifier`. The derived SSRC and the
  payload type (assumed 97, as the camera) are not confirmed against a capture.
  Sending a dual-stream share is not implemented.

### engine — in-call heartbeat for group calls — `implemented`

- Group calls were ended by the server with `group_call_ended` about a minute
  after we joined, even with another member connected and audio flowing both
  ways (live 2026-10-20: a WhatsApp Web member joined a link call, the call
  ended 62 s later with both shown connected). We never sent the
  `<heartbeat>` that WA Web's VoIP engine sends every `heartbeat_interval_s`
  (default 10 s). The engine now sends it to `<call-id>@call` once this
  account shows up as `connected` in the roster, every 10 s until the call
  ends. `BuildHeartbeat` existed but had no caller.
- Validated by `TestConnectedGroupMemberSendsCallHeartbeatUntilTheCallEnds`;
  not yet confirmed on a live call.

### signaling/engine — pre-key group epochs carry our device identity — `implemented`

- A group `enc_rekey` encrypted as `pkmsg` (a fresh Signal session) went out
  without `<device-identity>`. WhatsApp clients drop a pre-key envelope
  without the sender's ADV identity. Browser guests are always a fresh
  session, so they never accepted our key (live: no ack on any of five
  `enc_rekey`s to guests, while a WhatsApp Web member acked `msg` ones in
  ~200 ms), never sent media, and left after ~20 s. `BuildGroupEncRekey` now
  appends `<device-identity>` and refuses a `pkmsg` epoch without one, as
  whatsapp-rust does.
- Validated by `TestPrekeyGroupRekeyCarriesDeviceIdentity`.

### engine — log unexplained relay packets — `implemented`

- Browser guests in a call link still leave after ~20 s with no RTP reaching
  us; the only traffic from them is a few 44-byte non-RTP relay packets that
  were dropped without a trace. Inbound STUN-classified packets other than
  the usual allocate/consent replies, binding requests we answer, and
  unknown-kind packets now get a capped debug line (sizes and types only).
- Diagnostics only; no behavior change.

### engine/call-link — answer guests' relay latency probes — `implemented`

- Browser guests in a call link send the creator one `<relaylatency>` per
  relay (carrying the relay `transaction-id`), like a 1:1 caller electing a
  relay, and leave after ~20 s when nothing answers. Members on WhatsApp Web
  don't. We only answered probes on incoming 1:1 calls. Link calls now echo
  each probe for a relay we were also offered, with its transaction-id.
- Validated by `TestLinkRelayLatencyRepliesEchoOfferedRelays` (stanza shape);
  whether guests then send media is unconfirmed live.

### engine — group calls are ready once our audio reaches the relay — `implemented`

- `OnReady` fired only after the first inbound RTP decoded. Apps attach the
  microphone in `OnReady`, so in a group call where nobody had spoken yet we
  sent pure silence (live log: 1413 encoded sub-frames, all zero pulses) and
  the app never showed the call as connected. Group calls now fire `OnReady`
  on the first keyed RTP we send; 1:1 calls are unchanged. It fires once.
- Covered by the existing engine suite only; no new vector.

### call-link — voice links use WhatsApp's `/voice/` path — `implemented`

- `CreateCallLink` built voice links as `call.whatsapp.com/audio/<token>`,
  copying the signaling media word. WhatsApp's own voice links are
  `call.whatsapp.com/voice/<token>` (Baileys `CALL_AUDIO_PREFIX`), and the
  `/audio/` page is a 404 for whoever opens it. `JoinCallLink` and
  `PreviewCallLink` now also accept `/voice/` URLs.
- Validated by `TestCallLinkTokenNormalizationAndPublicURL`.

### engine/call-link — link calls connect before their key and key themselves — `implemented`

- A call-link call only gets a relay once someone else joins, and the key
  epoch was expected from that joiner. Media waited for both, so when no
  `enc_rekey` arrived (seen live: a WhatsApp Web friend joined our link, the
  roster showed them connected with PIDs, no rekey came from anyone) neither
  side ever connected and the call stayed silent until the friend left.
- Link calls now connect to the relay as soon as it arrives, with outbound
  audio gated until an epoch installs, as whatsapp-rust does
  (`MediaSessionSpec` with a zeroed key, gated until `apply_group_raw_epoch`).
- When this account created the link and no epoch has arrived 4 s after a
  roster with a remote PID device, it distributes one itself through the
  existing `enc_rekey` fan-out. Not yet confirmed against a real phone.
- Validated by `TestLinkCallMediaIsGatedUntilItsFirstEpoch` and
  `TestLinkEpochFallbackArmsOnlyForTheCreatorWithSomeoneToKey`.

### engine/group-audio-mixer — mix by wall-clock time, not by tick count — `implemented`

- The group mixer mixed one 10 ms chunk per `time.Ticker` tick, but a ticker
  drops ticks whenever its receiver is late (a busy CPU, a GC pause). Each drop
  left the mixer further behind real time until the 240 ms participant queues
  filled and started discarding audio, heard as choppy group calls on slower
  machines. `participantAudioMixClock` counts the chunks due since the mixer
  started and each tick mixes all of them, catching up at most 120 ms after a
  stall.
- Validated by `TestParticipantAudioMixClockCatchesUpMissedTicks`.

### mlow — encoder 4.4x faster, 90% fewer allocations — `KAT-verified`

- Ports the encoder speed-ups whatsapp-rust made after the revision this
  package was translated from (oxidezap/whatsapp-rust #1320, #1323/#1330, #1500,
  at `1f25f7e18faf328ed0dd8f57fc22db9fd44b1964`):
  - FFT plans: the factorization chain and every twiddle are computed once per
    (length, sign) and shared, with the same angle arithmetic as before, instead
    of `math.Cos`/`math.Sin` inside every butterfly. Bit-identical output.
  - Real FFTs run as one half-length complex transform plus a recombination.
    This rounds differently from the full-length transform, so packets are no
    longer byte-identical to before; round-trip quality is unchanged.
- Allocation-free hot loops, bit-identical: the FCB beam-search scratch and the
  pitch search's buffers are reused across calls (cleared, as `make` would give
  them), the LPC DCT tables are built once, and `addPulse`/`celpGetMaxiK` keep
  their temporaries on the stack.
- `BenchmarkEncode60ms` (one 60 ms frame): 7.16 ms → 1.61 ms, 1.63 MB → 170 KB and
  3722 → 623 allocations per frame. Decode is unchanged.

### engine/mute — `Call.SetMuted` announces this client's microphone state — `implemented`

- New `Call.SetMuted(bool)` / `Call.IsMuted()`, ported from the reference's
  `set_muted`/`mute_target`/`announce_muted_locked` (datasheet `call-mute.md`,
  reference `3987f7c809a0b1ca3296a0e9a4fbb7ce96ea3181`). Until now a consumer could only
  silence its own audio: the peer's call screen never showed us muted because nothing
  sent our `mute_v2` after the answer.
- Addressed through `engineCall.from`: `<call-id>@call` for a group, the caller for an
  answered incoming call, the answering device once an outgoing call is accepted. Muting
  applies locally first; unmuting only after the stanza is sent.
- While muted the send loop encodes silence (the player is still drained so it can't
  back up).
- Deviations, documented in the datasheet: a mute chosen while an outgoing call rang is
  announced from `onAccept`; `answer`'s own `mute_v2` now carries the current state
  instead of a fixed `"0"`.
- Validated by `engine_mute_test.go` (answered incoming, unmute-on-failure, ringing then
  answer, outgoing before/after accept, group target); full suite passes with `-race`.

### media-stats — per-call media counters and audio-health watchdog — `implemented`

- New `Call.MediaStats()` (authenticated/failed/unexpected-payload inbound packets,
  decoded frames, sent frames) and `Call.OnAudioHealth`, a port of the reference's
  `AudioHealthWatch` (datasheet `media-stats.md`): a stall alarm after 3s with no audio
  packets (from media start or the last packet), a silence alarm when a 2s window holds
  12+ packets and no decoded frame with the reason picked by dominance, re-alarming every
  10s. Also logged at warn. Validated by `media_stats_test.go`.


### media/group-receive — wire per-packet RED redundancy into `DecodeAudio` — `implemented`

- `MlowDecoder.SetRedundancy` was implemented and KAT-verified (`mlow/red`, module #14)
  but never called from anywhere outside `mlow/` — `d.redundancy` stayed `0` for the life
  of every decoder, so `Decode`'s `redundancy > 0` branch was dead code. Any packet
  arriving on PT 121 (WhatsApp's RED/SplitRed variant, sent dynamically once a stream is
  under loss) was decoded as if it were a bare PT-120 frame: the RED header bytes got
  range-decoded as if they were a TOC + body. `DecodeAudio` now calls
  `receiver.decoder.SetRedundancy(1)` when `authenticatedHeader.PayloadType ==
  rtp.RtpPayloadTypeMlowRed` (else `0`) immediately before each `Decode` call, matching
  the reference's `on_rtp`/`on_group_rtp` (`decoder.set_redundancy(payload_type ==
  RTP_PAYLOAD_TYPE_MLOW_RED)` before every decode — reference
  `e0ea6dde8ddc22820a77c2f1fa1a6531662fcff3`, `engine.rs:2154`/`:2315`). Per packet, not
  negotiated once for the call, since WhatsApp switches PT mid-stream. New
  `TestParticipantReceiveRegistryTracksRedundancyPerPacketPayloadType` sends one PT-120
  and one PT-121 packet through a real `DecodeAudio` call and asserts the exact
  `SetRedundancy` sequence (`[0, 1]`); confirmed it fails (`[1, 0]`) with the condition
  inverted. This does not yet use the RED redundant blocks to recover audio for a lost
  primary packet — the reference doesn't do that either, it only uses RED to correctly
  strip the envelope and decode the current/main frame — that would be a separate,
  larger feature on top.

### engine/signaling — `implemented`

- Offers older than the caller's 90s ring timeout are ignored. On reconnect
  the server replays call stanzas queued while the client was offline —
  including offers minutes old whose terminate sits right behind them in the
  same backlog. Treating such an offer as live rings the consumer and races
  the queued terminate (`OnIncomingCall` fires, then the call vanishes before
  `Answer` lands). The age comes from the wrapper's server-computed `e`
  attribute (0 on live delivery), so local clock skew cannot misfire the
  gate. Live-validated against a 16-stanza offline backlog.


### media/video-send — `implemented`

- `SetVideoOrientation` now also stamps the CVO rotation into the low two
  bits of the outbound video RTP extension's MediaFrameInfo (TS 26.114
  clockwise quarter turns). Receivers render by these in-band bits, not the
  stanza-level orientation, so a sender that left them zero showed its video
  rotated on any peer whose frames need rotation. Live-validated: relayed
  portrait video renders upright on the peer.


### engine/video-state — `implemented`

- On incoming 1:1 calls, `SetVideoEnabled` and `SetVideoOrientation` are
  parked until the deferred callee `<accept>` is actually on the wire, then
  applied in order. The engine reports `CallPhaseActive` on first decoded RTP,
  ~100ms before the mute_v2-deferred accept goes out; a consumer toggling its
  camera in that window (a call that starts as video) emitted a video-state
  stanza no real client sends pre-accept, and the caller's phone kept
  streaming video but went microphone-silent for the whole call.
  Live-validated: audio flows on calls answered as video.


### media/relay-fanout — `implemented`

- Bind and allocate on every relay in the offer for 1:1 calls, broadcast
  outbound packets to all of them, and merge inbound behind an (SSRC, seq)
  replay filter; the keepalive re-sends each relay its own allocate. Phones
  run client-side relay election shortly after accept and move their media to
  the offered relay they measured closest, so a callee bound to a single
  relay goes deaf 5–8 comfort-noise packets in (#21, #22); web callers never
  migrate, which is why single-relay binding appeared to work from WhatsApp
  Web. relaylatency probes are now answered only for relays present in the
  offer, so the election cannot settle on the caller's own nearest edge — a
  relay the callee holds no tokens for. Group calls keep the previous
  single-relay semantics. Live-validated against Android (consumer and
  Business), iPhone, and web callers; the live relay hop has no KAT vector,
  matching the validation state of the existing relay code.


### media/group-runtime — `KAT-verified`

- Hardened live group-call teardown by closing and detaching audio endpoints,
  accepted timestamp-less encrypted rekey controls, and added sanitized
  diagnostics for group media readiness and key installation.
- Corrected RTP CVO display orientation to use the standardized receiver
  quarter-turn value directly. Android portrait no longer receives the inverse
  rotation while iPhone portrait remains unchanged.

### api/upstream-group-call-adapter — `partial`
- Added a latest-upstream-Whatsmeow compatibility layer for initial ad-hoc and
  group-bound calls, active-call participant invite/ring, active-group
  preaccept/accept, call links, approval waiting rooms, hand state, and
  screen-share state. Unsupported call actions use binary nodes through
  `DangerousInternals` and the existing raw call hook; no Titan fork or
  `replace go.mau.fi/whatsmeow` directive is required.
- Preserved the existing 1:1 signaling path. Raw group controls are parsed once
  and receive the capture-shaped typed ACK, while unrelated call actions remain
  under upstream whatsmeow.
- Added public transaction-ordered participant/waiting-room snapshots,
  participant-attributed reactions/video, group-ID dialing, and browser-console
  coverage. Builder/parser and adapter KATs pass; fresh live end-to-end
  validation remains pending.

### media/group_rtcp_feedback — `partial`
- Corrected the wire contract from authenticated group traffic. Native
  post-recreation audio reports are 60-byte SR-only plaintexts with one RFC
  reception block plus an opaque eight-byte extension, protected to 74 bytes;
  they are not the 108-byte 1:1 SR+SDES plaintext previously reused here.
  The exact sanitized plaintext vector is pinned, while opaque extension
  calculation, empty-set shape, multi-report policy, and live acceptance remain
  explicit validation boundaries.
- Added the capture-backed contract for participant-indexed audio reception
  feedback. Each authenticated group SSRC retains independent sequence, loss,
  jitter, and sender-report timing state. The initial integration reused the
  verified 1:1 single-reception-block wire format per participant; the
  correction above replaces that historical behavior.
- Scaffolded the synchronized SSRC-indexed reception set and its two-stream KAT,
  then enabled the KAT when the stub bodies were implemented.
- Implemented one synchronized reception tracker per authenticated audio SSRC,
  deterministic report ordering, and exact sender-report routing. The
  two-participant KAT passes.
- Integrated the corrected 60-byte group SR into the live audio receive/ticker
  path. Every authoritative active audio SSRC produces one independently
  indexed 74-byte protected packet without SDES; departed SSRC state is pruned
  and a rejoin starts fresh. The unavailable opaque extension is zeroed, while
  the pre-audio baseline retains the verified 1:1 report as an explicit
  empty-set assumption.
- Made periodic report failures observable and retryable. First-send and partial
  failures report sent progress, consume no reused SRTCP indexes, and retry all
  active reports with fresh indexes on the next tick. Exact plaintext, protected
  length, leave/rejoin, retry, nil-input, and ticker-continuation KATs pass.

### web/initial_group_call — `partial`
- Added the capture-backed web-console contract for one audio-only multi-person
  start through `Client.GroupCallWithOptions`, separate established-call
  participant invitations, and incoming roster replay before Answer-driven
  connecting state.
- Implemented a distinct `start_group_audio` controller/HTTP/page path with
  trimmed alias-deduplicated targets, two-person validation, exactly one
  empty-group-JID API delegation, call ownership reservation, attach rollback,
  and a separate group-dialing lifecycle state.
- Gated established-call participant invitations on `CallPhaseActive` before
  recording pending outcomes, and gated the two People controls in the browser
  so group start is idle-only while Add people is ready/active-only.
- Added deterministic incoming roster replay ordering through the controller's
  SSE bridge before Answer-driven connecting state without synthesizing ready.
  Focused and full nested web KATs pass. Live group audio E2E remains pending.

### api/initial_group_call — `partial`
- Added the Task 1 capture-pinned Meowcaller API contract for an audio-only
  preselected group start, a selected-only public roster seed, stable public
  peer identity, and authoritative connected-device media readiness.
- Implemented `GroupCall` and `GroupCallWithOptions` with ordered exact
  normalization/deduplication, strict optional group-JID parsing, and one-shot
  delegation to Whatsmeow while leaving PN-to-LID resolution authoritative
  there.
- Added explicit group-scoped engine state, a transaction-zero selected-only
  public seed, cloned pre-callback invite snapshots, stable public peer
  handling, connected-device media derivation, and deterministic one-shot
  roster-then-key queue activation. Synchronous pre-return roster/key events
  attach to the returned call without losing their authoritative state.
- Review follow-up adds bounded and pointer-safe placeholder cleanup with
  owned-key zeroing, deep-cloned retained relay credentials, deferred
  pre-attachment readiness, serialized backlog activation, and strict
  PN/LID-only explicit group targets.
- Re-review hardens activation around in-flight roster rejection and recovery,
  rejects empty call IDs before placeholder allocation, and separates
  engine-owned from media-goroutine-owned credential lifetimes so every cloned
  call/relay secret is zeroed at its final use.
- Final review adds exact-match public roster recovery: a media-accepted lower
  transaction may replace only the precise pre-published transaction that media
  rejected, while any concurrent different or newer public state stays intact.
- Focused review/compatibility KATs, full tests, the full race suite, vet, and
  diff checks pass. CodeRabbit review was unavailable because its CLI is not
  installed. Live WhatsApp group audio E2E remains pending.

### voip/initial_group_call — `partial`
- Added the immutable capture contract for one initial preselected group offer:
  call-scoped routing, ordered self-plus-selected roster, Opus 8/16 kHz,
  network medium 3, local-only capability, and optional group JID.
- Recorded the transaction-11 self-only/outgoing gate and transaction-21 first
  connected-remote-PID plus group-relay readiness boundary. The module must
  preserve direct-call and singular active-invite behavior, install no state on
  discovery/send failure, and emit media readiness at most once after a group
  key epoch exists.
- Whatsmeow commit `fe7e4ad` adds the capture-shaped low-level builder and ACK
  parser, public ordered multi-target start API, immediately call-scoped keyless
  state, transaction-monotonic group relay readiness, and cloned optional group
  snapshots on `CallOffer`.
- Focused capture/orchestration/readiness/compatibility KATs, full tests, the
  full race suite, and vet pass. The live WhatsApp offer-to-ACK-to-rekey-to-media
  transition remains explicitly unvalidated. CodeRabbit review was unavailable
  because its CLI is not installed.

### web/group_call_outcomes — `KAT-verified`
- Added the web-test contract for rendering every authoritative roster
  transaction and correlating a successful invite submission to a one-shot
  `participant_join` only after WhatsApp reports a connected PID-bearing device.
- Intermediate invited/outgoing/receipt states remain visible without being
  mislabeled as joined; PID zero is explicitly valid.
- Implemented transient `group_state` and one-shot `participant_join` events,
  successful-target tracking, PN/LID correlation, deterministic selected-device
  reporting, and a live roster status line in the page. Failed submissions are
  removed from correlation and group transients do not replace lifecycle replay.
- Hardened the controller against stale old-call callbacks, duplicate normalized
  targets, PN/LID alias double joins, failed-answer busy state, and SSE
  reconnects that previously lost the latest authoritative roster.
- Staged PID-bearing joins that race synchronously with an in-flight invite
  result, publishing them only after success and discarding them after failure
  so the console cannot report both a failed invite and a false join.
- Implemented call-scoped in-flight/candidate tracking and covered synchronous
  success and failure ordering with focused controller KATs.
- Specified exact-call result ownership, serialized overlapping submissions, and
  atomic roster publication so stale callbacks cannot mutate or repopulate a
  replacement call.
- Implemented those ownership gates with a serialized submission boundary,
  pointer-safe result handling, and lifecycle-atomic roster/join publication;
  deterministic old-call, overlap, and blocked-publication KATs pass.
  Focused/full tests, race, build, and vet pass. CodeRabbit review was unavailable
  because its CLI is not installed.

### api/group_call_state — `KAT-verified`
- Added the capture-backed public contract for replayable, sanitized group roster
  transactions. Only `connected` participants with a PID-bearing selected device
  prove a join; invited/outgoing/receipt remain intermediate states.
- Relay credentials, key material, ciphertext, identity blobs, and raw
  capabilities are deliberately excluded from the public view.
- Implemented `Call.GroupState` and replayable `Call.OnGroupState` with deep-copy
  isolation. The engine publishes accepted snapshots before or after media
  startup while suppressing stale, rejected, and ended-call updates. Focused/full
  tests, race, build, and vet pass. CodeRabbit review was unavailable because its
  CLI is not installed.

### voip/group_key_epoch_fanout — `KAT-verified`
- Added the two-sided-capture contract for generating one shared 32-byte group
  epoch when nominated by `rekey="1"`, Signal-encrypting it independently to
  every other connected PID-bearing device, sending one direct captured-shape
  `enc_rekey` per recipient, and handing the same root to local media.
- Added the missing added-participant boundary: a decrypted inbound epoch
  installs the key on the keyless active-call invite and triggers its first
  media-ready event; existing active calls rotate in place without a second
  media-ready event.
- Whatsmeow commit `9e3da89` adds the exact direct wire builder, deterministic
  connected-device selection, one-root Signal fan-out, delayed local handoff,
  inbound/local epoch state installation, and the added participant's
  media-ready transition. Stale and identical epochs are ignored, conflicts are
  rejected, and failed fan-out never rotates local media. Focused/full tests,
  full race, build, and vet pass; live WhatsApp E2E remains pending. CodeRabbit
  review was unavailable because its CLI is not installed.
- Whatsmeow follow-up `b2f7cf5` recursively replaces binary node bodies with
  byte-length markers at the send-log boundary, preventing group rekey
  ciphertext and other binary secrets from entering debug output.

### media/group_key_epoch — `KAT-verified`
- Added the corrective two-sided-capture contract for one transaction-wide raw
  media epoch. The elected `enc_rekey` author distributes one shared root; local
  send keys derive with the self device ID and every receive key derives with
  that sender's device ID.
- Required in-place, concurrency-safe installation preserves RTP stream identity,
  sequence/timestamp counters, sender ROC, and receiver ROC. The older
  participant-scoped module is retained as superseded history.
- Implemented concurrency-safe raw-epoch installation on both media directions.
  Focused KATs prove new-key authentication, old-key rejection, unchanged SSRC,
  continued sequence/timestamp state, and receive ROC continuity across
  `0xffff → 0`.
- Replaced the superseded author-only registry path with one transaction-wide
  epoch installed into the live sender and every active receiver. The registry
  buffers future/pre-roster epochs, carries the current epoch to new roster
  members, rejects conflicts and malformed roots without partial mutation,
  ignores stale epochs, and clears queued key material at call end. Focused/full
  tests, race, build, and vet pass; live WhatsApp E2E remains pending.
  CodeRabbit review was unavailable because its CLI is not installed.
- Extended the same accepted epoch through the SRTCP key schedule. Audio and
  video sender reports rotate in place without resetting their SRTCP index or
  CNAME, late-attached senders inherit the current epoch, and incoming control
  packets exact-route to active participants across all nine deterministic
  relay-stream SSRCs. Video and app-data RTP now rotate with the same epoch,
  exact-route through independent per-participant contexts, and preserve
  participant-specific reassembly/deduplication state. Focused SRTCP derivation,
  all-stream send/receive, direct fallback, roster carry/departure, unknown
  SSRC, late-attachment, and concurrent-rekey KATs pass.

### voip/group_invite_accept — `KAT-verified`
- Added the capture contract for accepting a directed invitation into an
  already-active ad-hoc call. The enriched offer seeds transaction-ordered group
  state before eager preaccept, and both preaccept and active-group accept use
  `CALLID@call`; ordinary 1:1 offers remain direct.
- Corrected the accept timing from the immutable capture: the added endpoint
  invokes `acceptCall` and immediately sends exactly `audio`, `net`, and
  `encopt`, with no direct-call metadata. Its first inbound `mute_v2` arrives
  later and cannot trigger acceptance; ordinary 1:1 deferred acceptance remains
  unchanged.
- Corrected the contract to preserve the capture's missing-key boundary: the
  enriched offer has no encrypted 1:1 call key, so it registers pending the
  selected endpoint's later group rekey and cannot emit media-ready early.
- Pinned the active-group Answer path to the captured immediate accept ordering
  and exact child set, with retryable/coalesced state transitions; ordinary 1:1
  acceptance remains deferred.
- Coalesced callers now wait for the shared wire attempt and receive its exact
  result, preventing an overlapping Answer from reporting success when the sole
  accept send failed.
- Whatsmeow commit `81ff60c` parses and validates the enriched offer snapshot,
  registers the keyless active ad-hoc invite, preserves an installed key across
  retransmissions, and targets both eager preaccept and deferred accept at
  `CALLID@call`. Ordinary keyless 1:1 offers remain rejected. Focused/full tests,
  race, build, and vet pass; CodeRabbit was unavailable because its CLI is not
  installed.
- Whatsmeow follow-up `50f40b0` applies the same call-scoped target to mute,
  video-state, and hangup controls while preserving direct 1:1 routing.

### voip/group_rekey_directive — `KAT-verified`
- Added the immutable two-sided capture contract for preserving the
  endpoint-personalized `group_info rekey="1"` nomination on the typed group
  snapshot. Key generation, recipient fan-out, retries, and media send-key
  installation remain separate modules.
- Whatsmeow commit `7c95b5a` adds `RekeyRequested` to the typed snapshot and
  parses only the captured literal `"1"` as true. The absent and nominated
  endpoint KATs, full tests, focused race, build, and vet pass. CodeRabbit review
  was attempted but unavailable because its CLI is not installed.

### media/group_relay_refresh — `partial`
- Added the capture-pinned contract and implementation for rotating group relay
  credentials over the existing active DataChannel while preserving RTP and
  stream identity.
- Refined the contract so the refreshed Allocate packet, committed transaction,
  and inferred binding-response integrity key advance together only after the
  immediate relay send succeeds; a failed send leaves the prior credentials
  retryable.
- The critical group update now selects the active relay's rotated token,
  rebuilds and immediately sends Allocate under the group relay key, and commits
  the one-second keepalive packet and binding-response key only after that send
  succeeds. Failed sends retain the prior credentials and remain retryable.
  The capture contains no post-rotation binding-success packet, so the
  binding-response key remains an explicit protocol inference pending live E2E.
- Serialized keepalive and binding-response build/send operations with relay
  refresh so a control packet using old credentials cannot leave after a rotated
  Apply commits. Deterministic blocked-send KATs cover both orderings; the
  binding-key choice remains synthetic and the module remains partial.

### media/group_enc_rekey — `partial`
- Added the capture-authoritative participant rekey state machine: transaction-
  ordered buffering, delayed per-author epochs, exact-device/unique-user author
  resolution, per-receiver raw-key installation, duplicate protection, and
  departure pruning. The target ROC reset remains explicitly unvalidated for an
  already-active rollover.
- Wired typed Whatsmeow rekeys through the engine's pre-media queue into the
  participant registry. Synthetic RTP KATs prove wrong-key rejection before
  install, authentication after install, send-key preservation, delayed rekey
  handling, exact author targeting, sole-remote rejection, other-participant ROC
  and decoder continuity, and key cleanup when a call ends. Live group audio
  remains the end-to-end gate.

### web/group_participant_invite — `KAT-verified`
- Added the capture-authoritative browser-console envelope for a multi-target
  control request and one transient submitted/failed result event per singular
  invite.
- Implemented `add_participants` request decoding, active/non-empty validation,
  ordered plural delegation, and one transient success/failure event per target
  without replacing replayed lifecycle state.
- Added the comma/newline people picker, lifecycle-header protection, and
  explicit audio-only “submitted, not joined” guidance in both the page and
  README. Focused/full example tests, race, build, vet, and manual diff review
  pass. CodeRabbit was invoked twice but blocked by its free CLI rate limit.

### api/group_participant_invite — `KAT-verified`
- Added the capture-authoritative envelope for singular
  `Call.AddParticipant(ctx, target)` delegation and an ordered plural
  convenience loop. The web example will retain one independent singular
  signaling result per selected person.
- Added the engine injection point, public singular/plural method stubs, and
  three skipped KATs for exact delegation, validation/error preservation, and
  ordered all-target results. Existing tests, build, and vet remain clean.
- Implemented the engine adapter with active-call validation, shared target
  parsing, context-preserving singular Whatsmeow delegation, and wrapped
  failures. Focused/full tests, race, build, and vet pass; CodeRabbit's one test
  hardening finding was applied.
- Implemented `Call.AddParticipant` as the context-preserving singular façade.
  Its validation/delegation KATs, full tests, race, build, vet, and CodeRabbit
  pass; only the plural convenience stub remains.
- Implemented `Call.AddParticipants` as an ordered all-target loop with
  index-aligned errors. All module KATs now run and pass; full tests, focused
  race, build, vet, and CodeRabbit are clean.
- Updated the public `Call` description to state that a direct call may become
  an ad-hoc group call without claiming group media support.

### voip/group_participant_invite — `partial`
- Added the capture-authoritative datasheet for one active-call participant
  invitation. The proposed control path captures the established direct-call
  device capabilities, switches to the latest server roster after group
  conversion, resolves and discovers one target, builds one verified singular
  offer, stamps one stanza ID, and sends once.
- The module is intentionally audio-only and does not invent the unresolved
  companion-session preparation, optimistic membership, relay, media, or rekey
  behavior.
- Whatsmeow commit `0b82057` adds the call-state fields, four approved function
  envelopes, two sanitized capture cases for capability and roster behavior,
  and an offline send-boundary KAT. All three KATs are skipped on explicit
  stubs.
- Whatsmeow commit `f4b6c54` implements active-device capability parsing with
  cloned bytes and passes both captured offer/preaccept cases plus malformed
  wire validation. Roster and send KATs remain skipped on their stubs;
  CodeRabbit, full tests, focused race tests, build, and vet are clean.
- Whatsmeow commit `35d2eb6` atomically attaches the parsed peer device to an
  existing call and passes owned-byte, unknown-call, and focused race tests.
  Roster and send KATs remain skipped on their stubs; CodeRabbit is clean.
- Whatsmeow commit `78a9421` deep-copies either the connected direct pair or
  latest canonical group snapshot and passes both capture cases, invalid-state
  cases, and focused race tests. The singular send KAT remains skipped on its
  stub; CodeRabbit is clean.
- Whatsmeow commit `ba1fb72` implements one-target resolution, device discovery,
  duplicate rejection, verified offer construction, independent stanza ID
  stamping, and one send. All current unit KATs run and pass, including the
  offline send boundary with no optimistic mutation; live lifecycle wiring
  remains pending. CodeRabbit, full tests, race tests, build, and vet are clean.
- Whatsmeow commit `b5f9d94` seeds outgoing call state with an owned clone of
  the exact local active-device capability advertised in the initial offer.
  Ownership, full tests, race tests, build, vet, and CodeRabbit are clean; peer
  and connected lifecycle wiring remain pending.
- Whatsmeow commit `b75442b` captures the selected outgoing peer device and
  capability through the existing preaccept dispatcher, preserving normal event
  delivery and using sanitized warnings on malformed input. Integration, race,
  full, build, vet, and CodeRabbit checks are clean; incoming seeding and the
  connected gate remain pending.
- Whatsmeow commit `3f55d2d` seeds both local and peer active devices from an
  incoming offer while preserving existing offer/retransmit behavior. Tests,
  race, build, and vet are clean. CodeRabbit's claimed missing voip helpers were
  verified as a false positive: all six definitions exist and both packages
  compile and pass. Only the connected gate remains pending.
- Whatsmeow commit `3355bf6` opens the participant-invite gate when an outgoing
  call receives `accept`, while preserving selected-peer routing and normal
  event dispatch. Focused and full tests, race, build, vet, and CodeRabbit are
  clean.
- Whatsmeow commit `7dc1db1` opens the incoming gate only after the deferred
  `accept` send succeeds and only while the same call state remains registered.
  Unit coverage proves the identity guard and failed-send behavior; full tests,
  race, build, vet, and CodeRabbit are clean. The successful live send boundary
  remains explicitly marked for end-to-end validation.

### voip/group_invite_offer — `KAT-verified`
- Added the capture-authoritative datasheet for the singular active-call invite
  offer. The two-person picker capture proves that each selected invitee gets an
  independent offer and transaction track; the proposed low-level builder
  therefore accepts one bare-LID target, that target's device fan-out, and the
  existing ordered roster.
- The proposed wire form is deliberately separate from the 1:1 offer builder:
  Opus/16000, network medium 2, unencrypted destination list, and `group_info`,
  with no privacy, call-key ciphertext, `encopt`, device identity, group JID, or
  top-level capability.
- Whatsmeow commit `7aba50a` adds the approved value-parameter envelope, an
  explicit builder stub, and two sanitized capture cases covering connected and
  absent participant state.
- Whatsmeow commit `f39eba1` implements the singular builder, removes the KAT
  skip, and passes both capture cases plus missing call ID, target, creator,
  target-device, and participant-roster validation cases. Focused race tests,
  full tests, build, vet, and CodeRabbit review are clean.

### voip/group_call_state — `planned`
- Added the capture-authoritative datasheet for transaction-ordered group roster,
  relay, and `CALLID@call` routing state. The proposed envelope stores one parsed
  snapshot, preserves direct routing until group state exists, and refuses to
  recreate a call for late post-terminate updates. No production code changed.

### voip/group_call_state — `scaffolded`
- Added whatsmeow commit `507b4bd`: the internal full-snapshot state envelope,
  `applyGroupUpdate` and `signalingTarget` three-line stubs, and a six-case
  capture-derived vector covering direct routing, transaction gaps, ad-hoc
  upgrades, pending participants without PIDs, stale updates, and late
  post-terminate delivery. `TestGroupCallStateCorpus` is intentionally skipped
  until both state bodies are implemented; build, vet, and all other tests pass.

### voip/group_call_state — `partial`
- Added whatsmeow commit `63dc174`: `applyGroupUpdate` now holds the call-state
  lock, refuses missing calls and equal/older transactions, and atomically stores
  the complete newer snapshot. `TestApplyGroupUpdateCorpus` runs and passes all
  six capture-derived cases. The separate `signalingTarget` KAT remains skipped
  on its scaffolded body. Build, vet, and the full suite pass; CodeRabbit reported
  no findings when based on the local scaffold commit.

### voip/group_call_state — `KAT-verified`
- Added whatsmeow commit `5a6350b`: `signalingTarget` preserves participant
  routing for direct calls and switches to `CALLID@call` after an authoritative
  group snapshot is accepted, including ad-hoc groups with no group JID.
  `TestApplyGroupUpdateCorpus` and `TestGroupCallSignalingTargetCorpus` both run
  and pass. Build, vet, the full suite, and the focused race-enabled tests pass;
  CodeRabbit reported no findings. The scaffold-to-final diff contains only the
  two reviewed function bodies and their KAT split.

### voip/group_update_ingest — `planned`
- Restored the minimal datasheet template and group-call module registry for the
  capture-driven build. The human reviewer approved the immutable capture corpus
  as authoritative; the datasheet pins four raw JSONL boundaries by SHA-256 and
  proposes the typed group-update event/dispatcher envelope for review. No
  production code changed.

### voip/group_update_ingest — `scaffolded`
- Added whatsmeow commit `285aa8b`: the `CallGroupUpdate` event envelope,
  three-line `onCallGroupUpdate` handler stub, and four-case sanitized capture
  vector. `TestGroupUpdateIngestionCorpus` is intentionally skipped until the
  handler body is implemented; build, vet, and all other tests pass. The live
  dispatcher is not wired while the handler remains a stub, preserving existing
  behavior.

### voip/group_update_ingest — `scaffolded`
- Reconciled the datasheet with the now-verified group-state module. The proposed
  handler parses each update, delegates monotonic acceptance to
  `applyGroupUpdate`, dispatches only accepted typed snapshots, and keeps
  deferred ACK behavior for accepted, stale, late, and malformed deliveries.
  Corrected the registry dependency so ingestion depends on group state. No
  production code changed.

### voip/group_update_ingest — `KAT-verified`
- Added whatsmeow commit `f676cf1`: `group_update` now routes through the call
  dispatcher, parses into the typed snapshot, delegates monotonic acceptance to
  `applyGroupUpdate`, and emits `CallGroupUpdate` only for accepted state.
  Duplicate and post-terminate deliveries remain ACKed but suppressed. Malformed
  input logs sanitized metadata, emits `UnknownCallEvent`, leaves state
  untouched, and remains ACKed.
- `TestGroupUpdateIngestionCorpus` runs all four capture-derived fixtures and
  validates identity, group metadata, ordered participant/device/PID state,
  event payload, state storage, duplicate suppression, late-update suppression,
  and ACK attempts. The malformed fallback test also passes. Build, vet, full
  tests, and focused race tests pass.
- CodeRabbit was run twice. Its findings were rejected as review-context false
  positives: every allegedly missing group type and parser helper exists in the
  selected local base, and the compile/test gates exercise them successfully.
  The scaffold-to-final diff matches the reviewed handler and dispatcher scope.

### meowcaller — use whatsmeow's first-class call API
- Whatsmeow now owns 1:1 call signaling, call-key exchange, relay election, mute events,
  and independent video-flow transitions. Meowcaller consumes the typed handoff events
  and remains responsible for RTP/SRTP, MLow, H.264 framing, reactions, and diagnostics.
- Removed the duplicated `signaling` package and all raw-node/unsafe ack interception.
- Moved the QR-pairing browser call console into the standalone `examples/web` module.

### meowcaller — refine the video API to mirror the audio Source/Sink model
- Reshaped the ad-hoc video surface into the same shape as audio (whatsmeow-style callback
  registration + a Sink interface), so it reads like any mainstream media API:
  - **Receive**: `Call.ReceiveVideo(sink VideoSink)` (mirrors `Call.Receive`), with `VideoSink`
    (`WriteVideo`/`Close`), a `VideoSinkFunc` callback adapter (mirrors `SinkFunc`), and a
    built-in `AnnexBRecorder(path)` that records the peer's H.264 to a `.h264` file — the video
    analog of `WAVRecorder`.
  - **Send**: `Call.SendVideo(accessUnit []byte) error` — push one encoded H.264 access unit
    (Annex-B), the way you'd write a sample to a track; returns an error if media isn't up.
  - **State**: `Call.OnVideoState(func(VideoState))` with a typed `VideoState{Active, Upgrade,
    Orientation, Raw}`, replacing the raw `(state, orientation int)` tuple.
  - `Call.IsVideo()` unchanged.
  Replaces `OnVideoFrame` / `SendVideoFrame` / the int-tuple `OnVideoState`. Library carries
  only the types (`video.go`); the WebCodecs bridge stays in `examples/cli/video.go`. Lib +
  CLI build, tests green.

### meowcaller — ack the video upgrade with `type="video"` (fix mid-call audio→video upgrade)
- **Diagnosis** (live diag dump): on a mid-call `<video state="11">` upgrade, meowcaller acked
  with whatsmeow's generic **typeless** `<ack class="call">`, whereas the real WhatsApp client
  acks with **`type="video"`**. Without the typed ack the sender treats the upgrade as
  un-accepted and reverts to `state="0"` after ~5 s, never streaming video — the dump showed
  the upgrade arrive, the typeless ack, then revert, with **0 PT-97 packets**. (From-start
  video calls are unaffected: video is negotiated in the `<offer>`/`<accept>` handshake, so the
  upgrade-ack path is never used — which is why only from-start worked.)
- **Fix**: `onCallRaw` now sends a typed `<ack class="call" type="video">` for inbound
  `<video>` stanzas and skips whatsmeow's generic ack for them (returns "handled"). NOT
  VALIDATED pending a live upgrade re-test; if the typed ack alone is insufficient, the next
  candidate is an explicit `<video>` accept reply.

### mlow — decode the 0x92 SplitRed multi-frame container (video-call audio fix) — `KAT-verified`
- `MlowDecoder.Decode` now detects the `0x92 <count>` SplitRed container WhatsApp uses in
  video calls (DTX on): several sequential 60 ms MLow frames packed length-delimited in one
  RTP payload. meowcaller previously decoded the raw container as a bare frame —
  range-decoding the header bytes as audio → near-silence/noise (in a live video-call dump
  only **12 of 397** peer-audio frames had non-zero RMS). New `splitContainer` splits it;
  each sub-frame is decoded in order and concatenated. Additive and gated on the `0x92`
  marker, so the bare-frame KATs are unchanged (mlow KATs green). Surfaced by WaCalls
  `feat/video-calls` `decoder.go`; origin is the whatsapp-rust MLow decoder.

### meowcaller — bidirectional video media + orientation, based on WaCalls
- **Receive (confirmed live)**: `engine.runMedia` demuxes the recv loop by RTP payload type
  — H.264 (PT 97) → a second WARP pipeline on the video SSRC (participant slot 2) →
  SRTP-unprotect → `rtp.H264Depacketizer` → Annex-B reassembly on the marker →
  `Call.OnVideoFrame`. `onOffer` flags a video call via `signaling.OfferHasVideo`
  (`Call.IsVideo()`).
- **Send**: `Call.SendVideoFrame(annexB)` fragments an encoded H.264 access unit
  (`rtp.SplitAnnexB` → `PackageH264NALU`) into PT-97 RTP (video SSRC, marker on the last
  NAL, 90 kHz / 15 fps), E2E-SRTP-protects it via the new `MediaPipeline.ProtectRTP`, and
  sends it to the relay. Ported from WaCalls `callmanager_video.FeedCapturedVideo`.
  meowcaller carries *encoded* H.264 — no pure-Go encoder (the browser encodes).
- **Orientation**: inbound standalone `<video>` stanzas are dispatched in `onCallRaw` →
  `engine.onVideoStanza` → `Call.OnVideoState(state, orientation)`; the example bridge
  rotates the displayed canvas by orientation × 90°.
- **Video bridge moved to the example, not the library**: the ephemeral WebCodecs HTTP
  bridge now lives in `examples/cli/video.go` (package main). The library boundary stays the
  Call API (`OnVideoFrame` / `SendVideoFrame` / `OnVideoState`); the demo server (SSE `/in`
  display + orientation, POST `/out` camera) is example code. `autoaccept` starts one per
  call and prints its URL. Mirrors WaCalls's React + WebCodecs client (see README Credits).
- The send path and orientation rotation are implemented but not yet confirmed on a live call.
  Receive demux carries `// Source of truth:` links to WaCalls `callmanager_video.go` and
  emits a `video` diag stream per inbound frame.

### signaling/video — `<video>` advertise + inbound detect, ported from WaCalls — `KAT-verified`
- New `signaling/video.go`: optional `<video enc=h264 dec=h264 …>` advertisement on
  `BuildOffer`/`BuildAccept` (additive `Video bool` on the params — the audio path is
  unchanged), and `OfferHasVideo(node)` to detect an inbound video call by the `<video>`
  child. **Ported from WaCalls (jotadev66, MIT) `feat/video-calls` `2d6a1f6`** with
  `// Source of truth:` links; KAT (`video_test.go`) covers the advertise positions +
  detection. meowcaller's `CapabilityOffer` is already `…e4bb13`, matching the branch.

### rtp/h264 — H.264 RTP packetization, ported from WaCalls — `KAT-verified`
- New `rtp/h264.go`: `PackageH264NALU` (single payload / FU-A fragmentation),
  `PackageH264STAPA`, `SplitAnnexB`, and `H264Depacketizer` — RFC 6184 H.264
  packetization/depacketization, the codec layer for video calls. **Ported verbatim from
  [WaCalls](https://github.com/JotaDev66/WaCalls) (jotadev66, MIT) `feat/video-calls`
  `2d6a1f6`**; each function carries a `// Source of truth:` permalink to its WaCalls
  origin, and the KAT (`h264_test.go`, also ported) covers single-NALU / FU-A / STAP-A
  roundtrip and Annex-B split. First module of the WaCalls-based video support (see README
  Credits). Framing-agnostic, so it drops in cleanly; the SRTP/relay integration follows.

### diag — engine emissions: keying/ssrc/srtp/rtp/media/relay/stun/meta streams
- Wired exact `e.c.diag.Emit(...)` calls at the engine boundaries (nil-safe, so zero
  cost when diagnostics are off). `engine.go`: **keying** (outbound generated callKey,
  inbound decrypted callKey — raw hex) and **meta** (offer_sent/offer_received).
  `engine_media.go` `connectAndAllocate`/`runMedia`: **relay** (endpoint, relay keying
  material, every inbound relay packet), **stun** (allocate, consent ping, 1 Hz
  keepalive, binding-success), **ssrc** (derived participant SSRC + info string),
  **srtp** (media-key derivation inputs; per-frame `frame_unprotected` + decrypted
  payload; unprotect failures), **rtp** (inbound header: ssrc/seq/ts/pt/marker),
  **media_out** (per-frame source RMS + encoded payload + protected packet, hex),
  **media_in** (per-frame decoded sample count + RMS), and **meta** milestones
  (media_start, first_rtp_sent, first_rtp_in). Added an `rmsFloat32` helper and a
  keepalive tick counter; `UnprotectAudio` now binds its header for the `rtp` stream.
  Deferred to v2 (would touch session/srtp/rtp signatures): derived SRTP subkeys,
  per-packet ROC/IV/header struct, and raw PCM sidecar files (RMS only for now). Added
  a `diag` recorder KAT (JSONL output + nil-safety). build/vet/suite green.

### examples/cli — --diagdump <dir> flag (xmpp + log capture via a logger tee)
- New developer flag `--diagdump <dir>` (parsed out of `os.Args` before the positional
  dispatch). When set, the CLI builds a `diag.Recorder`, tees the zerolog stream via
  `zerolog.MultiLevelWriter(console, diagSplitter)`, and passes
  `WithDiagnostics(rec)` to `NewClient`. `diagSplitter` json-decodes each event and
  routes whatsmeow's `wa/Recv`/`wa/Send` stanza dumps (raw XML) to `xmpp.jsonl` and
  everything else to `log.jsonl`. Forces ≥ debug level so stanzas are captured, and
  prints a one-line warning that the dir holds raw key/media material. Captures the
  **xmpp** stream end-to-end; the engine-side exact streams (keying/srtp/rtp/media)
  follow. CLI build/vet green.

### diag — developer diagnostics recorder + WithDiagnostics client option
- New `meowcaller/diag` package: a `Recorder` that writes exact, per-category call
  diagnostics to per-stream JSONL files (`<dir>/<stream>.jsonl`). Stdlib-only,
  thread-safe, nil-safe (every method no-ops on a nil `*Recorder`), lazy file open,
  injects a `ts_ms`, and swallows write errors so diagnostics can never break a live
  call. New additive `Client` option `WithDiagnostics(*diag.Recorder)` (config/Client
  `diag` field) so the engine reaches it as `e.c.diag`. **Dev-only carve-out:** the
  recorder may dump raw secrets/media (callKey, SRTP/RTP bytes, PCM) — it is opt-in
  and off by default; the library's production zerolog logging stays sanitized.
  Foundation only; CLI flag and engine emissions follow. build/vet/test green.

### meowcaller — accept only on the first mute_v2 (not on later mute-state changes)
- The deferred `<accept>` is sent on the **first** `mute_v2` only (it arrives right
  after the relaylatency/transport). `onCallRaw` now gates on `acceptPending`: a later
  `mute_v2` — an in-call mute-state change (e.g. 1→0) — is logged at debug and ignored
  instead of re-running the accept path and re-logging "sending deferred accept" on
  every mute toggle. `sendAccept` stays the authoritative one-shot (re-checks
  `acceptPending` under the lock). Live-path glue; covered by call behavior, no unit
  test.

### opus — implement voip_settings parse + codec selection
- Landed the bodies scaffolded below. `ParseVoipSettings` json-decodes the
  stringly-typed blob (`encode.use_mlow_codec_v1`/`frame_ms`, `rc.target_bitrate`),
  defaulting `UseMlowCodecV1` to true unless the key is literally `"false"` (empty blob
  → MLow). `selectAudioCodec` returns Opus only for a present, explicit
  `use_mlow_codec_v1=false`. KATs enabled and passing
  (`TestParseVoipSettings`/`...Opus`, `TestSelectAudioCodec`). State:
  **implemented; KAT-verified**. build/vet/suite green. (CodeRabbit review skipped at
  maintainer request.)

### opus — scaffold voip_settings parse + codec selection (mlow vs Opus lever)
- First module of basic Opus support, picked when the server sets
  `encode.use_mlow_codec_v1=false`. New compiling surface, bodies are TODO:
  `signaling.VoipSettings` + `signaling.ParseVoipSettings` (the codec-relevant subset
  of the `<voip_settings>` JSON blob) and `AudioCodec` (`AudioCodecMlow`/`AudioCodecOpus`)
  + `selectAudioCodec` in the root package. `engineCall` gains a `codec` field, and
  `onOffer` (inbound) / `onCallAck` (outbound) now run `applyVoipSettingsCodec` to find
  the blob (`findChild`), parse it, and record the per-call codec — inert today (parser
  stub → defaults to MLow), so the live MLow path is unchanged. **Original glue, not a
  port:** the whatsapp-rust reference does not read `use_mlow_codec_v1` (it steers onto
  Opus by advertising only `<audio rate=8000>`), so the parser/selector carry no
  `// Source of truth:` line. KATs (`TestParseVoipSettings`/`...Opus`,
  `TestSelectAudioCodec`) wired to the captured sample blob and `t.Skip`-blocked on the
  stubs. State: **scaffolded**. build/vet clean, suite green.

### meowcaller — preaccept eagerly on inbound offer (preparation step)
- `<preaccept>` is now sent the moment an inbound offer arrives (in `onOffer`),
  independent of the later Answer/Reject decision — it is a preparation step that keeps
  the offer alive and joins the relay election while the integrator decides (a call the
  user goes on to decline has usually already been preaccepted). `Answer` now only
  commits to the call (marks accept-pending → `<accept>` on `<mute_v2>`, starts media);
  `Reject` declines after the preaccept already went out. Restores the original working
  recipe (preaccept → relaylatency → wait-for-`mute_v2` → accept).

### mlow — move per-frame encode/decode logs from debug to trace
- The routine per-frame encode/decode logs (`encode frame`/`encode frame: done`,
  `decode frame`/`decode active frame`, the per-frame "emitting silence" outcomes,
  `red depack: done`) fired ~50×/sec at debug level and flooded a live call. Moved
  them to **trace** (per the documented granularity: trace = per-frame state). Default
  debug output is now quiet; genuine rare events (buffer overflow, wrong frame size,
  RED-depack failure, unexpected standard-Opus packet) stay at debug. Full per-frame
  detail remains under `MEOW_LOG_LEVEL=trace`. KATs green.

### meowcaller — implement the managed calling API; collapse the CLI example
- Filled the managed engine (`engine.go` + `engine_media.go`) by lifting the entire
  calling orchestration out of `examples/cli` into the library: signaling (offer /
  preaccept / accept-deferred-until-`mute_v2` / relaylatency election / ack-relay /
  terminate), the `<ack>`/`<call>` node interception, and the per-frame relay media
  loop — driven by the `Call`'s `Player` (outbound) and sink (inbound) instead of
  mic/speaker. The hard-won relay recipe is preserved exactly (consent ping at t+0
  before any RTP, 1 Hz allocate+ping keepalive, no STUN binding-requests; the live
  path is `NOT VALIDATED`). Added the pure-Go audio decoders (`WAVFile`/`MP3File` via
  go-mp3 / `OpusFile` via pion/opus, with downmix+resample) and the `WAVRecorder`
  sink, plus a new opt-in cgo module `meowcaller/audio/malgo` (`Mic`/`Speaker`) so the
  core stays cgo-free. **`examples/cli` collapsed to a single `main.go`** (call /
  play / listen / autoaccept) — the loopback mode and all hand-rolled orchestration
  removed. All three modules build/vet clean; KATs green. Preaccept is deferred to
  `Call.Answer()` (the integrator decides Answer vs Reject); inbound calling still
  uses whatsmeow `DangerousInternals` pending its promotion to stable upstream API.

### meowcaller — scaffold the managed calling API (Client/Call/Player/audio)
- Began lifting the entire calling orchestration out of `examples/cli` into a managed,
  high-level library API so consumers write a handful of lines instead of hand-rolling
  signaling/relay/media. New compiling surface: `Client` (`NewClient(wa)`, `Call`,
  `OnIncomingCall`), `Call` (`Answer/Reject/Hangup`, `Subscribe/Play/Receive`, typed
  `OnReady/OnEnd/OnStateChange`), `Player` (discord.js-style audio player with
  `OnFinish`), and the `AudioSource`/`AudioSink` model (pure-Go `PCMStream`/`SinkFunc`;
  WAV/MP3/Opus decoders and the CGO `Mic`/`Speaker` follow). The internal `engine`
  (port of the example's coordinator + media loop) is stubbed; the public contract is
  locked. Wrapping the whatsmeow client pulls its tree into the library go.mod (root is
  the calling API; the codec stays light under `meowcaller/mlow`). Build/vet/KATs green.

### examples — move mlowtest under examples/mlow; rename voip example to cli
- Moved `cmd/mlowtest` → `examples/mlow` (stays in the root module — it only imports
  `mlow`) and removed the now-empty `cmd/`. Renamed the `examples/voip` example module
  → `examples/cli` (go.mod module path, README, and the in-tool command name updated;
  the hardcoded `wa-voip.db`/`meowcaller.db` session files are unchanged). Updated
  `scripts/mlow_file_test.sh` (`./cmd/mlowtest` → `./examples/mlow`) and the root
  `.gitignore` (`/mlowtest` → `/mlow`). Both modules build/vet/test clean.

### docs — remove datasheets, PLAN/MODULES/GLOSSARY; prune coderabbit config
- Removed the internal build-protocol docs: the `datasheets/` directory (30 files),
  `PLAN.md`, `MODULES.md`, and `GLOSSARY.md`. Dropped the now-obsolete
  `!datasheets/**` path filter (and its comment) from `.coderabbit.yaml`, keeping the
  generated-protobuf exclusion. No code touched; build/tests unaffected.

### docs — codify code style + logging conventions in AGENTS.md
- Added a binding **Code style and logging** section (and matching "what never
  happens here" bullets) to `AGENTS.md`: the style supplements (`any`, initialism
  casing, `var x T`, indent-error-flow), errors-over-crashes (library never panics
  on runtime/wire input), and the full zerolog logging contract — field-on-type /
  variadic plumbing defaulting to `zerolog.Nop()`, the zero-value-logger hazard, the
  hard no-secrets sanitization rule, boundary (not hot-loop) granularity, structured
  no-emoji form, and the level definitions. Documentation only.

### lib — propagate sanitized opt-in zerolog debug/trace across the stack
- Rolled the `session` logging convention out to every library package — `mlow`,
  `srtp`, `rtp`, `stun`, `signaling`, `relay`, `util` — so the whole call + codec
  path emits debug/trace. Stateful types (`RtpStream`, `SframeSession`,
  `RelayMediaChannel`, `MlowDecoder`, `MlowEncoder`) carry a `log zerolog.Logger`
  field set via an additive `WithLogger` option; stateless functions (HKDF, STUN
  encode/parse, stanza builders, RTP header/SSRC, SRTP key-derivation/crypt) take a
  trailing variadic `...zerolog.Logger` resolved by `pickLog`. Both default to
  `zerolog.Nop()` — silent and zero-cost unless the top-level program wires a logger,
  and **no existing exported signature or call site changed** (variadic/option are
  source-compatible). Granularity is per-frame / per-packet / per-key-derivation;
  no logging inside per-sample/per-symbol hot loops (rangecoder, FFT, filters stay
  silent). Logs are **sanitized** — only lengths, counts, `ssrc`/`seq`/`roc`,
  message/packet types, LIDs, flags; never key material, payload, ciphertext, PCM,
  tokens, or IVs (verified by an independent per-package adversarial secret-leak
  audit). All 28 module KATs stay green; `go build`/`vet`/`test`/`gofmt` clean.

### session — opt-in sanitized zerolog diagnostics (field-on-type)
- Established the repo-wide library logging convention on the root package
  (`MediaPipeline`, `CallSession`): a `log zerolog.Logger` field set via an additive
  `WithLogger(l)` functional option (`logging.go`), defaulting to `zerolog.Nop()` so
  the library stays silent and zero-cost unless the top-level program wires a logger.
  Added debug/trace at every boundary: session lifecycle + phase transitions (debug),
  pipeline init + key-derivation failures (debug), and per-frame protect/unprotect
  (trace). Logs are **sanitized** — only `ssrc`/`seq`/`roc`/byte-lengths/JIDs, never
  key material, payload, or PCM. Constructors stay source-compatible (variadic opts);
  KAT green, no behavior change.

### examples/voip — migrate CLI logging to structured zerolog (no emoji)
- Replaced the stdlib `log`/`Printf` calls (and all decorative emoji) across
  `main.go`, `call.go`, `media.go`, `loopback.go` with structured **zerolog** per
  the Beeper Go Guidelines. As the top-level program the command configures one
  console logger and embeds it in the `context`; callees resolve it with
  `zerolog.Ctx(ctx)`; the `coordinator` carries a logger field; whatsmeow's own
  logs bridge in via `waLog.Zerolog(...).Sub(...)`. Log keys are `snake_case`,
  errors carry `.Err(err)`, and levels span info/debug/warn/error. Logs are
  **sanitized**: callKey, relay key, and tokens are logged as byte-lengths only,
  never their contents. No library code or KATs touched (examples is its own
  module); `go build`/`vet`/`test` clean.
- Wired the context logger into the library calls so the demo surfaces the whole
  stack's debug/trace: `WithLogger` on `NewMediaPipeline`/`NewMlowEncoder`/
  `NewMlowDecoder`/`ConnectRelayMedia`, and the variadic logger on the `rtp`/`stun`
  calls. Added a `MEOW_LOG_LEVEL` env control (default `debug`) so
  `MEOW_LOG_LEVEL=trace voip call …` shows the per-frame trace across mlow, srtp,
  rtp, stun, relay, and the pipeline.

### audit — behavioral validation against the Rust reference (multi-agent)
- Ran a 28-module Go-vs-Rust behavioral audit (KAT + line-for-line fidelity +
  adversarial refutation). Result: **0 real behavioral divergences**; the flagged
  items were datasheet staleness, a provable CDF-accessor equivalence (#16 LR
  filt), and one genuine stub (#20). Fixes below.

### mlow/celp — drop dead smplCelpUvGain; pin + refresh mlow-celp datasheet
- Refreshing `mlow-celp.md` to the current `smpl_celp.rs` surfaced that the
  reference deleted three unused helpers as dead code (`e7b106d`):
  `smpl_reverse_into`, `smpl_interpol`, `smpl_celp_uv_gain`. Two were never ported;
  `smplCelpUvGain` existed in `celp_enc.go` with no callers (linter-flagged) —
  removed to mirror the reference. No behavior change (it was unused; `fcbgainsUV`
  /`uvGainIdxLen` keep their live users). Datasheet pinned at 41095d4.

### datasheets — pin + refresh all mlow datasheets to 41095d4
- All 16 mlow datasheets (#01–#16) now carry the `Reference pinned at:
  41095d4e6ba4610e054e9ede3af1d5e88a83faee` line. 8 had current verbatim and only
  needed the pin (rangecoder, toc, lpc, pulse, gains, lsf_quant, vad, red); 8 had
  drift and were refreshed to byte-identical current reference source: lsf, mem
  (smpl_mem seed-build + table relocated to silk_lsf_cos_tab.rs), noise (perc FFT
  twiddle restructure), decoder (had_error flag + cc args, params reshape),
  encoder (MlowError + cc args + seed pitch loader), postfilter, pitch, synth
  (smpl_nrgres comment cleanup). Documentation hygiene only — no behavior changed;
  the Go was already KAT-verified against the current reference.

### srtp/sframe — implement DeriveWarpAuthKey (#20, KAT-verified)
- Ported `derive_warp_auth_key`: `len==32` guard then HKDF-SHA256(empty salt, ikm
  = callKey, info = "warp auth key", 32). Was a `(nil,nil)` stub. Added a KAT
  against an independently computed HKDF-SHA256 vector — passes. Closes the #20
  functional gap.

### mlow/noise — FMA-defeat casts in smplGetEnv (#11)
- Wrapped the four load-bearing products in `smplGetEnv`'s loop in `float32(...)`
  so Go can't fuse `a*b + c` into a single-rounding FMA (the reference rounds each
  multiply separately). No observed divergence before, but the protective casts
  AGENTS.md mandates were missing. gennoise KAT still passes.

### MODULES.md — status corrections from the audit
- #08 pitch: was `verified (decode; estimator scaffolded)` — the estimator is
  KAT-verified (`pitchio_ground_truth.json`); corrected to reflect that.
- #13 synth: was `verified (...)` but `TestSynth` is `t.Skip`'d (no standalone
  `SynthInternalFrame` vector); corrected to `partial` per the status rule.

### call — module #28 KAT-verified (reference `41095d4e6ba4610e054e9ede3af1d5e88a83faee`)
- Implement the `CallRegistry` (root package `meowcaller`, porting `src/voip/registry.rs`):
  the thread-safe per-call map with `Insert`/`SetMediaTask`/`Phase`/`Transition`/
  `Snapshot`/`ActiveCount`/`Remove`/`AbortAll`, over a `sync.Mutex` + `map[string]*callEntry`.
  The `tokio::AbortHandle` model maps to **`context.CancelFunc`** (human-chosen): the
  media goroutine is spawned with a cancellable context and the registry stores
  `cancel`. Both pinned cancel behaviors are preserved — replace-and-cancel the old
  handle, and cancel an orphan handle attached to an unknown/removed call. Cancels run
  outside the lock (non-blocking). KAT (inline: bookkeeping contract + cancellation on
  remove/abort-all/replace/orphan, observed via `ctx.Done()`) passes, including under
  `-race`. CodeRabbit: clean. MODULES.md: #28 -> verified. **This completes the module
  registry (#01–#28).**

### session — module #27 KAT-verified (reference `41095d4e6ba4610e054e9ede3af1d5e88a83faee`)
- New root package `meowcaller` porting `src/voip/session.rs`: the `CallSession`
  phase state machine (validated transitions — `Ended` sink, `Idle→Calling` only when
  outgoing, the linear chain, idempotent self-loop) and `MediaPipeline`, which
  composes the verified `rtp` + `srtp` modules into the protect/unprotect path (RTP
  WARP header → E2E-SRTP encrypt → WARP MI tag, and the reverse; recv ROC tracked
  internally via `RecvRocTracker`). Built on whatsmeow `types.JID`. **Error-based**
  per the lower modules: `NewMediaPipeline`/`ProtectAudio` return `error`;
  `UnprotectAudio` keeps the reference's `Option` shape as `(rtp.RtpHeader, []byte,
  bool)`. KAT (inline, synthetic LIDs — no PII) passes: both lifecycle tables, the
  pipeline round-trip, and the **send=self-LID / recv=peer-LID ciphertext pinning**
  (the interop-load-bearing key direction). Composition only — the byte-level crypto
  is vector-pinned in its own modules. Datasheet refreshed to the current source
  (internal `RecvRocTracker`, `Option` new, roc-less unprotect, the new
  `recv_uses_peer_lid_for_recv` test) and pinned; deps corrected (it composes
  e2e_srtp/rtp/ssrc/warp, not the codec/relay/stanza the registry had guessed).
  **KAT-verified.**

### relay — module #26 (reference `41095d4e6ba4610e054e9ede3af1d5e88a83faee`)
- New `relay` package porting `src/voip/transport.rs`: `ClassifyRelayPacket` (the
  pure first-byte STUN/RTCP/RTP demux) is **KAT-verified** against the reference's
  inline assertions. The media transport — `ConnectRelayMedia`
  (UDP→DTLS→SCTP→DataChannel) + `RelayMediaChannel.Send`/`Recv`/`Close` — is a
  faithful port over **pion** (`pion/dtls/v3`, `pion/sctp`, `pion/datachannel`;
  adopted by human decision, now direct deps). pion's `dtls.Conn` is a `net.Conn`, so
  the reference's util-version `Conn` bridge isn't needed. These transport bodies
  carry `// NOT VALIDATED:` — like the reference (`connect_relay_media` "not
  exercised in CI"), there is **no vector**; they are validated only against a live
  relay. Added (beyond the reference's Rust-Drop cleanup) explicit error-path rollback
  in `ConnectRelayMedia` and a `Close` that tears the stack down in reverse — fixes a
  CodeRabbit resource-leak finding. CodeRabbit otherwise clean (its pion/dtls
  CVE-2026-26014 flag is moot: that affects ≤ v3.1.0; we pin v3.1.2). Relay datasheet
  re-mapped to `src/voip/transport.rs` (was mis-flagged UNMAPPED).

### signaling/stanza — module #25 KAT-verified (reference `41095d4e6ba4610e054e9ede3af1d5e88a83faee`)
- New `signaling` package porting `stanza.rs`: the call-control builders
  (`BuildOffer`/`Accept`/`Preaccept`/`Transport`/`RelayLatency`/`Heartbeat`/
  `Terminate`/`MuteV2`/`Reject`) + `EncodeLatency` + the capability blobs. Built on
  **whatsmeow's** `binary.Node` + `types.JID` (adopted by human decision; `go.mau.fi/whatsmeow`
  is now a direct dep — PLAN.md dependency policy amended accordingly). whatsmeow has
  no fluent `NodeBuilder`, so builders construct `Node` structs directly; JID params
  are passed **by value** (`types.JID`) — the reference's `&Jid` is always present, and
  value semantics avoid a nil-deref panic while keeping pure-builder signatures (no
  `error`). The load-bearing `<offer>` child order and the transport `protocol=0`
  (omitted only for type "9") rule are preserved. KAT (inline, mirrors the reference's
  six child-order/attr tests — synthetic LIDs, no PII) passes. CodeRabbit: clean
  (one nil-deref finding fixed by the value-JID change). **KAT-verified.**

### srtp/warp — module #24 KAT-verified (reference `41095d4e6ba4610e054e9ede3af1d5e88a83faee`)
- Added receive-side WARP MESSAGE-INTEGRITY verification with constant-time tag
  comparison. The existing byte-exact tag KAT now also rejects a changed
  participant key, tag, ROC, empty tag, and oversized tag. **KAT-verified.**
- Complete the `srtp/warp` module: `WarpExtProfile`/`WarpAudioPiggybackExt`/
  `WarpMITagLen` constants, `AudioPiggybackExtensionFor` (now implemented — fills the
  #22 rtp piggyback prerequisite), and `ComputeWarpMITag`/`AppendWarpMITag` (the
  HMAC-SHA1 WARP MESSAGE-INTEGRITY tag over `packet || roc_be32`). Implemented over
  stdlib `crypto/hmac`+`crypto/sha1`+`encoding/binary` (no new deps; SHA-1 is
  protocol-mandated by WARP, not a security choice). `AudioPiggybackExtensionFor`
  returns `*uint32` (the Go mapping of `Option<u32>`) so the rtp sequencer assigns it
  directly to `RtpHeader.ExtensionWord`. KAT (`kats.json` `warp_mi_tag4` over the
  sample packet + piggyback gating, synthetic — no PII) passes byte-exact.
  CodeRabbit: clean. Datasheet envelope corrected to `*uint32`. **KAT-verified.**
  Note: `sframe.DeriveWarpAuthKey` remains a stub — warp's MI tag uses the SRTP auth
  key, not the warp-auth key, so that helper still has no vector (validate at
  session/relay).

### session/authenticated-receive — KAT-verified (reference `2f001b5a3d6374cc5cf7177792c2a81f87a54080`)
- Split receive ROC handling into pure estimate and authenticated commit operations.
  The reference staircase KAT proves unauthenticated packets cannot advance the
  receiver rollover counter. `MediaPipeline.UnprotectAudio` now verifies the
  configured-length WARP MI tag before committing ROC or decrypting; wrong
  participant keys and changed tags are rejected, and the next valid packet remains
  receivable. **KAT-verified.**

### media/group-receive — KAT-verified
- Added the capture-pinned envelope and implementation for connected-device/PID
  activation, deterministic primary-audio SSRC routing, per-participant
  authenticated receive/ROC/decoder state, original-peer PID 0 continuity,
  participant departure pruning, and identity-labeled decoded frames. Meowcaller
  now consumes and retains `CallGroupUpdate` without replacing the public original
  peer. Rejected snapshots leave receiver metadata and transaction ordering
  unchanged, and pending snapshots enter the engine cache only after successful
  application. Focused synthetic composition KATs pass. **KAT-verified.**
- Preserve the authenticated direct receiver across transitional group snapshots
  that contain no connected remote PID-bearing devices. A local/self PID alone no
  longer suppresses that fallback. The transaction still advances, and the first
  actionable remote PID roster promotes the existing peer. The focused KAT targets
  the live add-to-call interruption condition by authenticating direct-peer RTP
  before and after a self-only-PID snapshot; live add-to-call E2E remains pending.
- Linked the self-exclusion and remote-PID readiness branch to the pinned capture
  contract. No runtime behavior changed.

### media/group-audio-mixer — partial
- Implemented bounded participant queues, independent two-frame prefill, 10 ms mix
  ticks, hard clipping, roster-gated departure cleanup, and single-speaker gain
  preservation. The deterministic composition KATs pass. The media loop now clocks
  mixed chunks into the existing sink while participant decoding remains
  independent after a group roster arrives; direct 1:1 calls retain the existing
  timestamp-aligned playout path through invite-only updates, drains buffered direct
  PCM when a second remote connects, and reframes internal 10 ms mix ticks into the
  public 960-sample sink contract. Live multi-speaker playout remains E2E unvalidated.

### voip/group-enc-rekey-ingest — partial
- Added the capture-pinned signaling datasheet for typed keygen-v2 `enc_rekey`
  parsing, existing Signal DM decryption reuse, 32-byte raw-key dispatch, delayed
  transaction handling, and sanitized failure behavior. Live call
  `D66652FC17BF1F8BBA898DE097B428FA` corroborated this as the next authentication
  boundary.
- Whatsmeow now validates and clones the capture-shaped envelope, reuses the exact
  outer-author Signal session for `msg`/`pkmsg`, decodes the decrypted
  `waE2E.Message`, validates its 32-byte `Call.callKey`, dispatches
  `CallEncRekey`, and preserves deferred ACKs on failure. Parser,
  malformed-envelope, cloning, metadata-only logging, and failure-router KATs pass;
  live Signal decryption of the 79-byte application envelope is observed, while a
  post-fix authenticated group-audio retest remains pending.

### rtp/ssrc — module #23 KAT-verified (reference `41095d4e6ba4610e054e9ede3af1d5e88a83faee`)
- `rtp` package gains SSRC derivation + participant-LID helpers:
  `DeriveWasmParticipantSsrc` (HKDF-SHA256 with salt=slot-word LE32, ikm=callId,
  info=lid → LE u32) via the #17 `util.HKDFSHA256`, `DeriveWasmRelayStreamSsrcs`
  (all 9 slots), `FormatE2ESrtpParticipantID` (delegates to the extracted
  `util.FormatParticipantID`), and `E2EParticipantIDVariants` (deduped recv-path
  LID variants). Per the standing convention the derivation returns
  `(uint32, error)` — the error is impossible for 4-byte output but bubbles rather
  than panics. KAT (`kats.json` voip_crypto ssrc_slot0/1 + the participant-id format
  rules + a variants check, synthetic — no PII) passes. CodeRabbit: clean.
  **KAT-verified.**

### rtp — module #22 KAT-verified (reference `41095d4e6ba4610e054e9ede3af1d5e88a83faee`)
- New `rtp` package porting `rtp.rs` + `rtcp.rs`: the WhatsApp RTP header (16-byte
  speech / 20-byte `0xdebe` DTX) encode/parse, the Opus payload classifiers
  (`IsOpusDtxPayload`/`IsOpusMlowSpeechPayload`/`IsOpusPrimingPayload`/...), the
  on-wire size estimator, the send-side sequencer (`RtpStream` with marker latch +
  seq/timestamp wrap), and RTCP compact reports (208/209) + Sender Report (200).
  Implemented over stdlib `encoding/binary`+`bytes` (no new deps). `Option` returns
  map to `(val, bool)` classifications; the SR NTP fraction uses faithful `float64`
  truncation (the KAT's `nowMs` lands on a whole second, so frac=0). The sequencer's
  piggyback branch calls the scaffolded `srtp.AudioPiggybackExtensionFor` (lands with
  #24; not on the rtp KAT path, `warpPiggyback=false`). KAT (`kats.json` rtp + rtcp,
  synthetic — no PII) passes byte-exact across all eight cases. CodeRabbit: clean.
  Adds an `rtp → srtp` package dep (no cycle — `warp.rs` doesn't import rtp).
  **KAT-verified.**

### srtp/warp — prerequisite scaffold (reference `41095d4e6ba4610e054e9ede3af1d5e88a83faee`)
- Scaffolded `AudioPiggybackExtensionFor` + `WarpPiggybackStartPacket` in the `srtp`
  package so #22 rtp compiles against the real warp surface (AGENTS.md directive #5).
  Body is a TODO stub; lands with module #24. **scaffolded.**

### stun — module #21 KAT-verified (reference `41095d4e6ba4610e054e9ede3af1d5e88a83faee`)
- New `stun` package: the RFC 5389 TLV encoder (`EncodeStunRequest` with HMAC-SHA1
  MESSAGE-INTEGRITY + CRC-32 FINGERPRINT), the WASM/APK allocate builders
  (`BuildWasmStunAllocateRequest`/`BuildAndroidStunAllocateRequest`), the WhatsApp
  ping, the response classifiers/parsers (`IsStunPacket`, `StunMessageType`,
  `ParseStunAttributes`, `ParseStunErrorCode`, pong matching, ...), and the minimal
  protobuf subscription/descriptor encoders (`CreateVoip/ApkSenderSubscriptions`,
  `CreateApkStreamDescriptors`). Implemented over stdlib `crypto/hmac`+`crypto/sha1`,
  `hash/crc32.ChecksumIEEE` (same reflected IEEE poly as the verbatim bitwise loop),
  and `encoding/binary` varints — no new deps. `Option` returns map to Go
  `(val, bool)` classifications (no panics; `hmac.New` is infallible). KAT
  (`kats.json` stun + stun_proto sections, synthetic tx/keys — no PII) passes
  byte-exact across all eight cases: CRC-32, attr/endpoint/native-sub, MI-only and
  MI+FINGERPRINT requests, WASM allocate + ping, attribute parse round-trip, the
  three protobuf blobs, APK allocate attrs, and pong matching. CodeRabbit: clean.
  Datasheet envelope refreshed (dropped the removed
  `build_native`/`build_minimal`/`rust_stun_allocate_request`; `Option`-shaped
  returns). **KAT-verified.**

### srtp/sframe — module #20 KAT-verified (reference `41095d4e6ba4610e054e9ede3af1d5e88a83faee`)
- `srtp` package gains SFrame E2E media encryption: per-participant key derivation
  (`FormatSframeParticipantID`/`SframeInfoLabel`/`DeriveE2eSframeKeyForParticipant`),
  the `SframeSession` with `Encrypt`/`Decrypt`, and the AES-128-GCM (non-standard
  16-byte nonce, via `cipher.NewGCMWithNonceSize`) + varint-header machinery.
  Implemented over stdlib `crypto/aes`+`crypto/cipher`+`encoding/binary` (no new
  deps); the reference's `encode_varint`/`decode_varint` are the identical stdlib
  unsigned LEB128 (`binary.AppendUvarint`/`Uvarint`), and the shared mod.rs
  `format_participant_id` is ported. **Error-based** (no panics): the 32-byte callKey
  check yields `errBadCallKeyLen`, AES invariants bubble. `Decrypt` returns
  `([]byte, bool)` mapping the `SframeIn` enum — `ok=false` is the plain-Opus
  pass-through classification (GCM auth is the sole discriminator, fail-closed). KAT
  (`kats.json` sframe section, synthetic — no PII) passes byte-exact: participant
  id/label, peer key32, counter→IV, varint header + round-trip, encrypt_out, plus
  encrypt/decrypt round-trip, wrong-key fail-closed, and plain-Opus pass-through.
  CodeRabbit: clean (one doc-comment finding was a false positive — the comment is
  present). Datasheet envelope refreshed (dropped the removed `MbedtlsHKDFSHA256`;
  error returns). **KAT-verified.** `DeriveWarpAuthKey` is left a stub — no KAT here;
  it is implemented and validated under #24 warp.

### srtp/hbh — module #19 KAT-verified (reference `41095d4e6ba4610e054e9ede3af1d5e88a83faee`)
- `srtp` package gains the hop-by-hop SRTP path: `SrtpKeyingMaterial` /
  `LibsrtpSessionKeys` types, the two-stage WA-SFU KDF derivation
  (`DeriveHbhSrtpKeyUplink`/`Downlink`, `KeyingFromHbhKey*`), libsrtp session-key
  expansion (`ExpandLibsrtpSessionKeys`), the RTP AES-ICM nonce (`BuildRtpICMNonce`),
  and the libsrtp AES-ICM cipher (`CryptRtpPayload`). Implemented over stdlib
  `crypto/aes` (block-by-block, no new deps). **Error-based** (no panics): the
  30-byte length check yields `errBadHbhKeyLen`, AES invariants bubble the
  `crypto/aes` error. The AES-ICM counter is libsrtp's 2-byte-carry variant
  (byte 15 → carry into 14), **not** a 128-bit CTR — ported exactly via per-block
  AES so the vectors match (a `cipher.NewCTR` would carry across all 16 bytes and
  diverge). KAT (`kats.json` hbh_srtp section, synthetic `hbhKey` — no PII) passes
  byte-exact: uplink key30, master key/salt split, session key/salt/auth expansion,
  ICM nonce, and AES-ICM cipher_out + round-trip. CodeRabbit: clean. **KAT-verified**.

### srtp/e2e — module #18 KAT-verified (reference `41095d4e6ba4610e054e9ede3af1d5e88a83faee`)
- New `srtp` package: `E2eSrtpKeys` + `DeriveE2eKeys`/`DeriveE2eKeysFromRaw`
  (HKDF-SHA256 master via the #17 `util.HKDFSHA256` → AES-CM PRF session keys),
  `BuildE2eRtpIV`, `CryptPayload` (AES-128-CTR), and the `RocTracker` (send,
  monotonic) / `RecvRocTracker` (recv, RFC 3711 guess-index) ROC trackers. Bodies
  implemented over stdlib `crypto/aes`+`crypto/cipher` (no new deps). **Error-based
  throughout** (no panics): the `<32`-byte guards return `errShortKey`, and the AES
  16-byte key/IV invariants bubble the `crypto/aes` error rather than aborting —
  matching the hkdf decision. KAT (`srtp/testdata/kats.json`, copied verbatim from
  the reference; synthetic callKey/LIDs, no PII) passes byte-exact: peer/self key
  derivation, RTP IV, AES-CTR cipher_out + round-trip, and both ROC trackers across
  wraps/reorder/late-packet. CodeRabbit: clean. **KAT-verified**.

### util/hkdf — module #17 KAT-verified (reference `41095d4e6ba4610e054e9ede3af1d5e88a83faee`)
- New `util` package: `HKDFSHA256(salt, ikm, info, length) ([]byte, error)` — the
  single HKDF-SHA256 extract-and-expand primitive every VoIP key schedule reduces
  to. Implemented over the **Go 1.25 stdlib `crypto/hkdf`** (zero new deps;
  `x/crypto` avoided per the protobuf-only mandate). **Deviates from the reference**:
  where the Rust `.expect()`/`debug_assert`s on the >8160-byte (255*32) bound, this
  forwards the `crypto/hkdf` error so a bad length bubbles up instead of aborting the
  caller — `crypto/hkdf.Key` already returns `([]byte, error)`, so the wrapper just
  passes it through. KAT (`util/testdata/rfc5869_hkdf_sha256.json`, RFC 5869 Appendix
  A Test Cases 1-3) passes byte-exact. Datasheet refreshed and pinned. CodeRabbit:
  clean. **KAT-verified**.

### mlow — seed-ROM table architecture (port of the upstream refactor)
- **pitch tables** now expand from a 2.3 KB seed ROM (`pitch_seed.bin`) instead of
  the ~33 KB `smpl_pitch_tables.json` blob. `pitch_seed.go` ports `smpl_pitch_seed.rs`:
  manual protobuf parse → range-decode the blocksegs bitstream (217 blocksegs) →
  `gen_blocktracks` (187) → integer `dcmf_to_cmf` for the idx/delta-lag/transition
  CDFs. `LoadPitchTables` now calls `buildPitchTablesFromSeed`. Validated **byte-
  identical** to the old JSON tables (all 8 `PitchTables` fields DeepEqual); full KAT
  suite still green. (cc + lsf seeds follow.)
- **cc tables builder** (`cc_tables.go`, port of `smpl_cc_tables.rs`): expands the
  2.1 KB `cc_seed.bin` into the nrgres/gains (A/E), LTP-gain (C), and pulse split/
  runlen (B) CDFs — integer `dcmf_to_cmf` + the SILK fixed-point split/runlen model
  (`lin2log`/`log2lin`/`sigm_Q15`/`stirling`) + carried gain-reconstruction rodata.
  Cross-checked **byte-identical to the old `cc_blob`** for every group it replaces
  (`TestCcTablesVsOldBlob`). Decode/encode rewiring to these accessors + the Group-D
  `SmplMem` rebuild + dropping `smpl_cc_blob.bin` follow.
- **cc seed wired + `smpl_cc_blob.bin` dropped**: decode (`gains.go`/`pulse.go`/
  `pitch.go` gain loop) and encode (`encoder.go`) now read the `CcTables` accessors
  instead of the heap window for Groups A/B/C/E. `SmplMem` is rebuilt from the pitch
  seed (`buildSmplMemFromSeed`) serving only the Group-D pitch lag/contour window
  (GCC/GNrg = 0). The ~102 KB `smpl_cc_blob.bin` is removed. All decode/encode KATs
  stay bit-exact (e2e decode corr 0.9867, byte-exact entropy, pitch contour, tone
  round-trip). Every new function carries its `// Source of truth:` pin.
- **LSF seed wired + 3 LSF blobs dropped** (`lsf_seed.go`, port of `smpl_lsf_seed.rs`):
  the 30 KB `lsf_seed.bin` expands into all three LSF runtime structs — `LsfCb`
  (quantizer codebook), `SmplTables` (stage-1/2 decode CDFs), and `SmplSynthTables`
  (decoder synthesis tables) — replacing `lsf_cb_dump.bin` (136 KB) +
  `smpl_tables.bin` (20 KB) + `smpl_synth_tables.bin` (65 KB). The float expansion
  is load-bearing: cInv symmetric fill, `matrix_mult_transp_16`, `laroia` →
  sqrt-then-reciprocal `rot_apply_wght`, integer `dcmf_to_cmf`, scalar `unpack8`,
  and the stage-2 flat-pointer walks (Qlvls/cmf/numBits, exactly `ST2_LEN`=9593).
  **FMA hazard:** Go contracts `a*b + c` into a fused multiply-add on amd64/arm64
  (one rounding), diverging 1 ULP from the reference's separate rounding; every
  load-bearing product is wrapped in an explicit `float32(…)` conversion to force
  the intermediate rounding. Validated against the reference's own golden `to_bits`
  constants (bit-exact) and field-by-field against the old blobs: every int +
  non-transcendental f32 **bit-identical**, sqrt-derived `we`/`wie`/`matrices`
  within 3 ULP, log2-derived `bits`/`num_bits` within 1 ULP (matches the upstream
  note). The seed-build intentionally trims two synth tables vs the pre-seed blob
  (`valtables` width = `numQlvls`, `centroids` omits the never-read grid==16 row);
  values bit-exact on every overlapping entry. `LoadLsfCb`/`LoadSmplTables`/
  `LoadSmplSynthTables` now delegate to the seed builder; the protobuf blob loaders
  and helpers are removed. Full decode/encode KAT suite stays bit-exact.

### mlow — upstream sync (reference `ed12f35..41095d4`): robustness guards
- Ported the two codec-behavioral fixes from the upstream review commit `543302e`
  (everything else in the 9 new reference commits is non-behavioral — see below):
  - `pulse.go`: zero the whole subframe split when either half's `smplSplit3537`
    returns the corrupt `-1` sentinel (C `smpl_pulse_coding`), instead of copying
    `-1` into `Subfr`.
  - `vad.go`: reject a short capture buffer up front in `ProcessPacket` so the
    fixed-stride frame loop can't index out of range.
  - tightened `TestEncodeRoundTripsATone` to `> 0.7` (matches upstream; we get 0.89).
- The other 8 upstream commits are non-behavioral for our port: a table-storage
  refactor (seed ROM vs blob — same table values), per-frame perf (scratch reuse,
  in-place CDF reads, FFT twiddle precompute — "codec output byte-identical"), typed
  errors / dead-code, and test-vector regeneration + comment cleanup.

### tooling — `mlowtest` CLI + file test script
- `cmd/mlowtest`: `encode` (raw s16le mono 16 kHz → MLow `.bin`) and `decode`
  (`.bin` → WAV, or `-raw` s16le). The `.bin` container is `"MLW1"` + per-frame
  uint16 length-prefixed MLow frames.
- `scripts/mlow_file_test.sh`: `enc <audio> <out.bin>`, `dec <in.bin> <out.wav>`,
  `roundtrip <audio> <out.wav>` — ffmpeg decodes any input (mp3/m4a/wav/...) to
  16 kHz mono PCM, then this repo's `cmd/mlowtest` encodes/decodes. Self-contained
  (Go only). The Rust build (whatsapp-rust-voip) ships an identical script over its
  own binary; the two interoperate **by file** — a `.bin` from one decodes with the
  other — without either codebase referencing the other. Verified: same `.bin`
  decoded by Go vs Rust → corr 1.000000.

### mlow/encoder — module #16 classifier + entropy coder KAT-verified (reference `ed12f359a086b28e807ba236f0977af1000859fe`)
- Ported the voiced/unvoiced classifier 1:1 from `smpl_signal_mode.rs`:
  `SmplGetSignalMode` (five voicing strengths — pitch correlation, VAD, spectral
  tilt, harmonicity, short lag — plus per-stream `VuvMode` hysteresis →
  `voicing_strength`), `BuildF2w`, `HarmStrengthAt`, `spectralHarmonicity`. KAT
  `TestSignalModeGroundTruth` threads one `VuvMode` over the C dump
  (`sigmode_ground_truth.json`): voicing_strength **max_err 1.2e-07** (< 1e-4),
  voiced decision matches C every frame; `HarmStrengthAt` within 0.034.
- Implemented the full entropy encoder (`EncodeSmplFrame`) — the exact inverse of
  the byte-exact decoder — from `encode.rs`: `encodeSmplLsf`, `encodeSmplPulses`
  (+`encodeSplit3537`), `encodeSmplGains`, and the voiced `encodeSmplPitch` with
  the lag-contour wire coder (`encodeLagsWire` / `smplLagsPredictorAfter`) over
  the embedded pitch tables (`LoadPitchTables`, `smpl_pitch_tables.json`). The
  decode path now records the raw entropy symbols it reads (pulse `MagRuns`/
  `SignSyms`, gain `GainMain`/`GainDelta`) so the encoder replays them exactly.
- KAT `TestEntropyEncoderByteExact`: decode→re-encode is **byte-exact on 61
  fully-unvoiced active frames** from the real capture (LSF + pulses + gains),
  modulo trailing range-coder zero padding the peer encoder trims (the decoder
  never reads it; verified by re-decode). KAT `TestPitchBlockRoundTripsContour`
  (the reference's own test): the voiced lag encode round-trips through
  `DecodeSmplPitch` — reconstructed `BlockLags` == encoded `laginds`.
- Remaining: `Encode` (pcm→wire) still returns `ErrEncodeUnimplemented` — it needs
  the analysis DSP front-end (`smpl_analyze_frame_st`: LPC analysis, pitch
  estimator, perceptual weighting, bitrate control, CELP/LSF quantization), a
  large soft-divergent effort (no byte-exact vector; only a tone-correlation
  round-trip). The entropy coder it would feed is done and verified.
- This is the last codec (mlow) module; modules #17+ are the crypto/transport/
  signaling stack.

#### encoder front-end build (toward Encode pcm→wire)
- **smpl_perc ported + KAT-verified** (perc.go): the perceptual-weighting model
  (`PercModelState`/`SmplPercModel`/`SmplPercAc2a` — mixed-radix FFT power spectrum
  → bidirectional mel masking → perceptual LPC response) and the bitrate controller
  (`BitrateController` — per-subframe pulse budget + importance). KATs: FFT
  round-trip, perc-model smoke (zero→0, DC→R[0]>0, A[0]=1), and the active-unvoiced
  pulse budget = 23/subframe matching the C dump. (Reuses the existing fft.go.)
- **smpl_pitch_enc estimator ported + KAT-verified** (pitch_enc.go): the full
  multi-stage `SmplPitch` — HP-filter + 2x downsample, stage-1 autocorrelation,
  coarse upsample, block-track survivor search (`get_maxi_k`), full-res per-block
  refinement, fractional upsample, and the rate/prev-lag/spectral-harmonicity
  survivor biases. `LoadPitchTables` now also parses `blocktracks`; `ResetCond`
  implemented. KAT `TestPitchEstimatorGroundTruth` (pitchio_ground_truth.json, 48
  active frames): **exact** `laginds`/`blockseg_idx`, pitchcorr max_err 7e-07,
  avg_lag exact, harm within 1.8e-07.
- **smpl_celp CelpEncoder ported** (celp_enc.go, datasheet datasheets/mlow-celp.md):
  the closed-loop excitation encoder — perceptual impulse response, ACB/LTP gain
  search (`calcAcbGain`), greedy + delayed-decision beam FCB pulse search
  (`smplFcbSearch`/`smplFcbSearchDeldec` with pitch-sharpening cross-terms +
  signature dedup), gain quant (`calcGainsV`/`celpQuantGainUv`), and the per-subframe
  orchestrator `EncodeSubframe` returning pulses/indices/reconstructed excitation.
  Smoke KATs (`encode_{unvoiced,voiced,voiced_fractional_greedy}_runs`) pass: all
  search paths run and produce correctly-shaped output. Reuses cbAcbgains/acbgN/M.
  Full bit-correctness arrives with the end-to-end tone round-trip after wiring.
- **analysis wiring → `Encode(pcm)` complete** (analysis.go): ported
  `smpl_analyze_frame_st` 1:1 — per internal frame it runs the VAD, encoder HP
  (ARMA2), LPC analysis, the bit-exact LSF quantizer (+ conditional coding), the
  perceptual model, the multi-stage pitch estimator + voicing classifier, the CELP
  excitation encode, and candidate selection (voiced LTP / unvoiced nrgres / silent),
  committed to a shadow synth (`SynthInternalFrame`) for warm history.
  `MlowEncoder.Encode` now sanitizes → analyzes → `EncodeSmplFrame`. **KAT
  `TestEncodeRoundTripsATone`: encode a 550 Hz tone → decode through the byte-exact
  decoder → reconstruction tracks the input at correlation 0.89 (> 0.5).** This is
  the full codec round-trip — the mlow encoder is complete. The shadow-synth chain
  (`SynthInternalFrame`, `SmplLTPSubframePred`, `SmplNLSF2A`, `SmplGainLin`,
  `SmplLTPFracGain`, `QuantNrgRes4`) is now exercised e2e — the last `NOT VALIDATED`
  markers are cleared. CodeRabbit clean.

### mlow/decoder — module #15 KAT-verified (audible milestone) (reference `ed12f359a086b28e807ba236f0977af1000859fe`)
- Implemented the top-level `MlowDecoder` 1:1 from `decoder.rs`: RED strip → TOC
  routing (std-opus / SID / inactive → silence) → active-frame decode (3 chained
  internal frames: LSF → pulses → pitch/gains → reconstruct → CELP `SynthFrame`) →
  per-packet harmonic postfilter → clamped 60 ms PCM, with cross-frame state
  (`SmplDecoderState`) persisting across calls. Added `SmplDecoderState`
  (wiring CelpDecState + HarmPostfilterState, now that both exist).
- KAT `TestE2EDecodeMatchesUseSmpl` decodes the real `inbound_capture_frames.json`
  stream and matches the libopus useSmpl reference PCM
  (`ref_usesmpl_expected.raw`): exact length + **lag-0 Pearson correlation 0.9867**
  (> 0.95; not bit-exact due to noise PRNG + reference -ffast-math). This is the
  first audible milestone — the full decode pipeline produces correct PCM.
- This also validates synth's full CELP output end-to-end; synth #13 → verified
  (CELP path), `SynthInternalFrame` (WASM-domain alt, unused on the decode path)
  remains the only `// NOT VALIDATED` body. CodeRabbit: 2 findings (per-function
  Source-of-truth pins; correlation div-by-zero guard) → fixed, re-review clean.


### mlow/red — module #14 KAT-verified (reference `ed12f359a086b28e807ba236f0977af1000859fe`)
- Implemented `DepackSplitRed` 1:1 from `red.rs`: the SplitRed header run (redundant
  blocks `0x80|code`,`size`), the main marker, and frame extraction as zero-copy
  subslices, with the four sentinel errors. KAT `TestDepackSplitRed` covers the
  reference's inline cases (one redundant+main, header-only+main, empty, bare-frame
  rejection). CodeRabbit: 0 findings.


### mlow/vad — module #12 KAT-verified (reference `ed12f359a086b28e807ba236f0977af1000859fe`)
- Implemented the SILK VAD fixed-point port 1:1 from `smpl_vad.rs`: the SILK
  primitives (smulwb/smlawb/smulww/smulbb/smlabb, sat16, clz/ror/lin2log/sqrt_approx/
  sigm_q15, rshift_round), the 2-band allpass filterbank (incl. the in-place stages),
  HP filter, GetNoiseLevels, GetSA_Q8, and the per-packet DTX hangover.
- KAT `TestVadGroundTruth` matches the C enc_dump (smpl_VAD_GetSA_Q8_c) on
  `mic_clip.raw`: per-frame `spact` (<1e-4) and packet `coded_as_active_voice` exact.
  CodeRabbit: 0 findings. (Reused `silkInt16Max` from lpc.go.)
- Also folds in two earlier doc changes (no separate commit, all local): the AGENTS.md
  rule that MODULES.md Status must track KAT reality (CR flags / agent fixes), and the
  stale-status corrections (rangecoder/mem/toc/lpc → verified).


### mlow/celpdec — CELP synthesis: excitation verified, full output e2e (reference `ed12f359a086b28e807ba236f0977af1000859fe`)
- Implemented the decoder-side C-float CELP synthesis (`CelpDecState.SynthFrame` +
  `lpcInterpol`, `acbDequant`/`acbSynthesize`, `pitchSharp`, `synLTPBasis`,
  `celpDecode`, `filtAR16`, `fcbGains`) and `CelpDecParams`, ported 1:1 from
  `smpl_celpdec.rs`. Transcribed the small ACB-gain codebooks (`cbAcbgains{HR,LR}Q14`)
  as a prerequisite. Reuses `SmplNLSF2A`, the noise generator, and the HP postfilter.
- KAT `TestExcPre` drives the full decode chain (LSF→pulses→pitch/gains→reconstruct→
  SynthFrame) and validates the deterministic pre-noise excitation against the C
  `exc_pre` dump per subframe: unvoiced 752/0, voiced 292/0, worst 1.86e-9. The noise
  and HP-postfilter stages SynthFrame composes are each KAT-verified in their modules;
  the full combined PCM is validated end-to-end by the decoder. CodeRabbit: 0 findings.
- Moved the CELP types out of synth.go into `celpdec.go`. `inbound_capture_frames.json`
  + `exc_pre_lags.json` copied into testdata.


### mlow/noise — gennoise core KAT-verified (reference `ed12f359a086b28e807ba236f0977af1000859fe`)
- Implemented the CELP noise-generator core 1:1 from `smpl_gennoise.rs`:
  `SmplGetNormalizedBitrate`, `SmplDecodeResnrg`, `NewNoiseGenerator`, and
  `SmplCelpGenNoise` with all its helpers (`smplRand` LCG, `smplGenRandPulses`,
  `smplGetEnv`/`smplGetEnv0`, the MA1/AR1/ARMA1/MA2 filters, `smplSpecFact2`
  spectral factorization, the noise DCT + matrix mults, `addNoiseUV`) — voiced and
  unvoiced paths.
- KAT `TestGenNoise` passes **bit-exact** against the instrumented-C
  `gennoise_vectors.json` (copied into testdata) — noise[80], the output generator
  state (env_last, out_state_uv/v), and the PRNG seed transition, across all three
  paths (voiced / unvoiced-no-pulses / unvoiced-with-pulses). CodeRabbit: 0 findings.
- Reused `smplResNrgBias` (synth.go); named the noise matrix mults distinctly to
  avoid the `matrixMultTransp16` collision with lsf_quant. The datasheet's bundled
  perc front-end + bitrate controller remain for the encoder module.

### mlow/postfilter — HP comb + harmonic KAT-verified (reference `ed12f359a086b28e807ba236f0977af1000859fe`)
- Implemented the post-LPC HP (pitch-harmonic) comb 1:1 from `smpl_harmcomb.rs`
  (`SmplHpPostfilter` + `SmplPfFir3`/`SmplFiltArma2`/`SmplGetHpCoefs` + the unrolled
  `pfFiltAR1`/`pfFiltAR2`/`pfFiltMA1`, `smplCalcHPCoefs`/`newCoefs`/`rampDn`) and the
  per-packet harmonic postfilter from `smpl_harm_postfilter.rs` (`SmplHarmPostfilter`
  + `harmPostfilterCore`, the LP-filter bank, `harmFiltMA16Sym`).
- KATs `TestHpPostfilter` (hp_postfilter_vectors.raw) and `TestHarmPostfilter`
  (harm_postfilter_vectors.raw, both copied into testdata) pass within the i16 output
  LSB (1/32768) — the reference is -ffast-math so it's not bit-exact through the
  near-unit-circle pitch comb; the harmonic transition zero-input response is bounded
  by 6e-4 on near-silent voiced→silence boundaries, as in the reference. CodeRabbit: 0.
- `SmplCombPostfilter` (the Region-1 excitation comb) stays a stub: it's gated off
  (`SMPL_TAIL_REGION1` == false), never invoked on the decode path, and has no
  standalone vector. Named the harmonic helpers distinctly (`harmDotProd`/`harmNrg`)
  to avoid clashing with lsf_quant's `dotProd` / noise's `smplNrg`.

### mlow/synth — module #10 scaffold + NLSF reconstruction verified (reference `ed12f359a086b28e807ba236f0977af1000859fe`)
- Scaffolded the full low-band synthesis envelope (TODO stubs with `Source of truth:`
  pins spanning smpl_synth.rs / smpl_celpdec.rs / smpl_nrgres.rs): `SmplNLSF2A`,
  `SmplGainLin`, `SmplLTPFracGain`, `SmplExcGainState`, `SmplPitchSynth`,
  `SmplFrameSynth`+`New…`, `SmplLTPSubframePred`, `SynthInternalFrame`, the C-float
  CELP path (`CelpDecParams`, `CelpDecState`+`New…`+`SynthFrame`), and `QuantNrgRes4`.
- **Implemented + verified `LoadSmplSynthTables` and `SmplReconstructNLSF`** (with the
  helpers `smplNLSFLaroiaWeights`/`smplNLSFDecorr`/`smplStabilizeNLSF`). The loader
  decodes the embedded `mlow/smpl_synth_tables.bin` (zlib+protobuf, `internal/tables`
  regenerated with the `SmplSynthTables` message + `f4ToGo`/`f5ToGo` helpers). KAT
  `TestSmplReconstructNLSF` quantizes each `lsf_quant_io.json` record and requires the
  reconstruction to match the captured `qlsf` (≤1e-3; rec 3 excluded as in the
  reference). CodeRabbit: 0 findings.
- The frame-synthesis bodies (`SynthInternalFrame`, `SynthFrame`, etc.) remain stubs:
  no standalone vector — validated end-to-end (`e2e_vectors.json`) by module #15
  decoder; `TestSynth` skips with that reason.
- `SmplDecoderState` intentionally **omitted** — its `Harm` field is a
  `HarmPostfilterState` from module #11 (not built); lands at #11 / #15 integration.

### mlow/synth — module #10 synth bodies implemented (NOT VALIDATED) (reference `ed12f359a086b28e807ba236f0977af1000859fe`)
- Ported the remaining self-contained synth bodies 1:1: `SmplNLSF2A` (+`smplNLSFPoly`),
  `SmplGainLin`, `SmplLTPFracGain`, `SmplLTPSubframePred` (+`smplFracLTP`/
  `smplExcGainApply`/`smplFir8`/`smplFloorF32`/`smplLPCSynthesis`), `SynthInternalFrame`,
  `NewSmplFrameSynth`, and `QuantNrgRes4` (+ the `nrgresShapeCB4Q10` codebook). Each
  carries a `// NOT VALIDATED:` marker — no passing KAT exercises them yet (they're
  e2e-gated via #15); landed ahead of their vector per explicit human direction.
- `SynthInternalFrame` omits the reference's Region-1 comb / HP postfilter (gated off
  by `SMPL_TAIL_REGION1`/`SMPL_HP_POSTFILTER`), which need module #11.
- Enabled the previously-skipped `TestDecoderReconstructsCQlsf` (its prereqs #06 +
  #10-reconstruct are now built) — passes; removed the duplicate `TestSmplReconstructNLSF`.
- Still stubbed: `CelpDecState.SynthFrame` / `NewCelpDecState` — the C-float CELP path
  always runs noise (#13) + postfilter (#11), so it needs those scaffolded first
  (directive #5). CodeRabbit: 0 findings.

### mlow/gains — module #09 KAT-verified (reference `ed12f359a086b28e807ba236f0977af1000859fe`)
- Implemented `DecodeSmplGains` 1:1 from `decode_smpl_gains`: main+delta gain CDFs,
  the gain reconstruction (deliberate adjacent-rodata read via the heap window), and
  the per-subframe bucketed nrgres CDF with the gain-derived sign-mask address shift.
  Signed arithmetic shifts (`>>14`, `>>31`) kept on `int32`; address math `wrapping`
  on `uint32`.
- KAT `TestDecodeSmplGains` passes: LSF(0)→pulses(0)→gains reproduces `gain_q[]` and
  `nrg_res[]` for every `gains_vectors.json` frame. CodeRabbit: 0 findings.
- No unbuilt requisites — the chain (LSF #05, pulses #08) was already done.

### mlow/pulse — module #08 KAT-verified (reference `ed12f359a086b28e807ba236f0977af1000859fe`)
- Implemented the excitation pulse decode 1:1 from `decode_smpl_pulses`: the
  triangular pulse-count prior (NB/config-0 path), the recursive subframe split
  (`smplSplit3537` via `mem.CDFAt` on g_cc-relative bases), the run-length magnitude
  block, and the batched uniform sign reads — all `wrapping` arithmetic as plain Go
  `uint32`/`int32`. `Mem8Static` reads the one static rodata table.
- KAT `TestDecodeSmplPulses` passes: LSF(0)→pulses(0) reproduces the per-subframe
  counts and full signed pulse vector for every `pulse_vectors.json` frame.
- CodeRabbit review: one minor finding (divide-by-`p3` zero-guard) resolved with an
  `// ASSUMPTION:` note (the reference divides unguarded; we stay bit-faithful).
- This unblocks module #07 pitch's decode KAT (the range coder now reaches the pitch
  block).

### mlow/pitch — module #07 decode KAT-verified (reference `ed12f359a086b28e807ba236f0977af1000859fe`)
- Implemented the decode side `DecodeSmplPitch` 1:1 from `decode_smpl_pitch`: the LTP
  gains loop (gain/filter CDFs from `mem.GPitch`+offsets, keyed on p6 and the
  `prev_*` predictors), the primary lag (absolute vs delta off `st.PrevLag`), the
  217-entry contour-map search, the optional 64-symbol fine lag, and the fractional
  per-segment Q6 reconstruction. All `wrapping` address/count arithmetic as plain Go
  `uint32`/`int32`.
- KAT `TestDecodeSmplPitch` passes (now unblocked by #08): LSF(0)→pulses(0)→pitch(0)
  reproduces lag/contour/gain_idx/filt_idx/int_lag_q6 for every `pitch_vectors.json`
  frame. CodeRabbit review: 0 findings.
- **Estimator side stays scaffolded** (`SmplPitch`/`LoadPitchTables`/`ResetCond` are
  still stubs): it's the known encoder soft-divergence (~0.03 vs C) and needs the
  pitch-tables protobuf asset, the `pitchio_ground_truth.json` vector, and a human
  tolerance decision before it can be done.

### reference — all mlow runtime tables migrated to protobuf (reference `ed12f359a086b28e807ba236f0977af1000859fe`)
- Drove a reference refactor (`refactor(voip): store all mlow runtime tables as
  protobuf`, `ed12f359a086b28e807ba236f0977af1000859fe`, pushed) migrating the three remaining postcard table blobs —
  `smpl_synth_tables`, `lsf_cb_dump`, `smpl_pitch_tables` — to zlib+protobuf
  (`tables.proto`), joining `smpl_tables` and the cc_blob. **Every** mlow runtime
  constant table is now protobuf, so each byte-identical blob loads in the Go port
  (postcard is Rust-only). Added reusable nested wrapper messages (`F1..F5` float,
  `U1`/`I1..I4` int) plus per-table messages (`SmplSynthTables`, `PitchTables`,
  `LsfCb`); the runtime structs keep their native shape, converted at the load/gen
  boundary. Dropped the now-unused `postcard` dependency and the dead
  `load_blob`/`make_blob` helpers. Blobs regenerated; decode is bit-identical (full
  reference suite green except the pre-existing golden encoder-path divergence).
- Datasheets `mlow-synth`, `mlow-pitch`, `mlow-lsf_quant` updated: loaders shown as
  `load_blob_prost` + prost-mirror note, and the Go-asset `TODO(human)`s resolved to
  the settled convention (production blob at the package root under the reference's
  filename; KAT JSON stays in `testdata/`). No meowcaller code change yet — the
  per-module proto messages/blobs land when each Go module is built.

### mlow/lsf_quant — module #06 KAT-verified (reference `ed12f359a086b28e807ba236f0977af1000859fe`)
- Implemented the encoder-side LSF vector quantizer: the VQ_temp Mahalanobis
  shortlist, the RD beam (`0.5*order*log2(werr)*RDw_adj + bits`) with per-coeff
  stage-2 clamps and the one-coeff-flip refinement, and the conditional path
  (`LsfQuantCond` — reg-blended prev NLSF → cond centroid via `rot_apply_wght`).
  Bit-exact vs the C reference over all `lsf_quant_io.json` vectors
  (`TestLsfQuant`): `qi[]` exact, `qlsf` within 1e-4. A faithful f32 port — all
  arithmetic stays `float32`, transcendentals computed in f64 and narrowed (matches
  the reference closely enough that no `qi` tie flips).
- `LoadLsfCb` decodes the codebook from `mlow/lsf_cb_dump.bin` (the reference's
  byte-identical zlib+protobuf blob, embedded at the package root). `internal/tables`
  regenerated with the shared `F1..F5`/`U1`/`I1..I4` wrappers and the `LsfCb` message.
- Note: `lsf_quant` is encoder-side; the float-comparison `qi[]` decisions inherit
  the reference's exactness here, distinct from the known encoder pitch-estimator
  soft-divergence (module #07/#16).

### mlow/lsf — module #05 KAT-verified + protobuf LSF table asset (reference `c697c36ffa7875c304ceea9154be30b66cada914`)
- **Reference change (pushed):** `refactor(voip): store the smpl LSF tables as
  protobuf` (`c697c36ffa7875c304ceea9154be30b66cada914` on `feat/voip-media-stack`). Re-encoded the reference's
  `smpl_tables.bin` from zlib+postcard to zlib+protobuf (`tables.proto`
  `SmplLsfTables`), mirroring the cc_blob, so the byte-identical blob is decodable
  in Go (postcard is Rust-only). Verified bit-identical decode: the protobuf
  round-trip equals the old postcard blob; the only suite failure
  (`golden_roundtrip_no_regression`) pre-exists on clean HEAD (known encoder-path
  divergence) and is unaffected.
- **meowcaller:** module #05 `lsf` **implemented + KAT-verified**. `DecodeSmplLsf`
  (selector → grid → 16 stage-2 → extra, with the no-match predictor reset) and the
  encoder-mirror `SmplAdvanceLsfState` are bit-exact against `testdata/lsf_vectors.json`
  (`TestDecodeSmplLsf`). `SmplLsfState` carries the reference's two extra encoder-only
  lag-predictor fields (`PrevLagblk`/`PrevLagidx`), which the advance-mirror resets but
  the decoder does not.
- `LoadSmplTables` inflates + `proto.Unmarshal`s the production blob `mlow/smpl_tables.bin`
  — the reference's own filename, at the **package root** (not `testdata/`, a fixture
  dir), mirroring `smpl_cc_blob.bin`. Convention: KAT inputs live in `testdata/`;
  production assets keep the reference name at the package root. `TestLoadSmplTables`
  cross-checks the decoded blob against the captured `testdata/smpl_tables.json`.
  `internal/tables` regenerated for the new messages; datasheet refreshed to `c697c36ffa7875c304ceea9154be30b66cada914`.

### mlow/mem — protobuf table blob (reference `b90291b1ae979d504adf71d9555b3daf5c7325b1`)
- The reference now stores the cc_blob heap window as a zlib-compressed protobuf
  (`tables.proto`). meowcaller adopts the **shared schema**: embeds the reference's
  exact `smpl_cc_blob.bin` and decodes it through the generated `internal/tables`
  package (zlib inflate + `proto.Unmarshal`). Dropped the JSON embed and the local
  `genmem` generator. New (sole) third-party dep `google.golang.org/protobuf` — as
  whatsmeow uses; PLAN.md updated. KAT still green (pointers/accessors unchanged);
  mem SOT permalinks re-pinned to `b90291b1ae979d504adf71d9555b3daf5c7325b1`.

### reference sync — local checkout to `oxidezap/whatsapp-rust-private`@`674e85164b35ca19115dfebcf605708d15951ee7`
- Converted the local Rust reference into a real git checkout of
  `oxidezap/whatsapp-rust-private` (branch `feat/voip-media-stack`) and reset to the
  tip `674e85164b35ca19115dfebcf605708d15951ee7` (== our SOT pin; the public-repo permalinks are unchanged — commits
  cherry-pick onto `oxidezap/whatsapp-rust`).
- Verified every datasheet's embedded verbatim against the current tree. Result:
  **all current except `mlow-encoder`**. The supposedly-stale `pitch`/`synth`/
  `noise`/`decoder` and `call`/`relay`/`session` are fully current — their sources
  just span multiple files (and the orchestration ones live in the tokio `src/`
  crate). All built-module datasheets (toc, rangecoder, mem, lpc) are current.
- `mlow-encoder` (#16, unbuilt): ~208 verbatim lines diverged because the encoder
  source was **reorganized** — old combined `analysis.rs` split into `analysis.rs`
  + `smpl_pitch_enc.rs`, and the pitch estimator changed (the known ~0.03
  divergence). Faithful refresh = restructuring to the new file layout, deferred to
  when module #16 is built (local reference is now current, so it ingests correctly
  then).

### reference sync (patch `d441e5fa…current`)
- Applied the upstream `wacore/src/voip/mlow/*.rs` source changes to the local
  reference. Net effect on **built** modules: none functional.
  - `smpl_mem.rs`: loader refactored (runtime tables now zlib+postcard `.bin` via
    new `smpl_tables_blob::load_blob`; the inline JSON parse became a `#[cfg(test)]`
    generator helper). The `SmplMem` memory model and **all accessors are
    byte-identical** → `mlow/mem` Go and tests unchanged. The heap-window data is
    verified identical (same regions + `g_cc/g_nrg/g_pitch/clk`), so our embedded
    `smpl_cc_blob.json` stays valid. Datasheet `mlow-mem.md` updated to the current
    source and the packaging change; SOT permalinks stay pinned to the ported
    commit `674e85164b35ca19115dfebcf605708d15951ee7…`.
  - `toc.rs`, `rangecoder.rs`, `smpl_lpc.rs`, `silk_lsf_cos_tab.rs`, `smpl_perc.rs`
    are **not** in the patch → `toc`, `rangecoder`, `mem` cosine table, and the
    `lpc` scaffold/FFT-dependency are unaffected.
- Not applied: the binary `.bin` blobs (patch lacks full index lines) and the
  `smpl_cc_blob.json` / `smpl_tables.json` deletions — we keep the JSON as our data
  source (the `.bin` are an upstream re-encoding of identical data).
- Flag: the patch also changed the reference for not-yet-built modules
  (`smpl_decode`, `smpl_lsf_quant`, `smpl_synth`, `smpl_pitch_enc`, `analysis`,
  `encode`). Their pre-written datasheets now carry stale verbatim source; they will
  be re-ingested from the (now-current) local reference when each module is built.

### mlow/lpc
- implemented: smplLPCInterpol/Idx (per-subframe NLSF interpolation) + lpcIsStable
  / lpcStabilize. nlsf2a is a caller-supplied closure (the encoder #16 passes
  synth's smpl_nlsf2a), so no synth dependency here. No direct vector — verified by
  1:1 port (build/vet + the module's other KATs stay green); exercised transitively
  by the encoder. **Module #04 is now fully implemented** (only the interpolation
  pair lacks a direct KAT).
- implemented: the analysis front-end — smplWindowLPC20 (sin/cos window) and
  smplLPCAnalyzeWithF2 (zero-pad → real FFT → power spectrum → brute_dct autocorr
  → Schur ac2rc → rc2a → bandwidth expand). The shared portable mixed-radix FFT
  (rfftForwardOrdered + cfft/fftRec/smallestFactor) landed in mlow/fft.go, ported
  from smpl_perc.rs. TestFrontEndAMatchesC passes: windowing exact (|dwin|≈5e-10),
  A within 5e-3 on above-floor frames (FFT-internal rounding only, as documented).
  Only smplLPCInterpol/Idx remain stubbed (need the decoder's nlsf2a closure).
- implemented: smplA2NLSF16 — the fixed-point silk forward A→NLSF — plus its
  helpers (silk_rshift_round / smlaww / div32 / bwexpander_32 / a2nlsf_trans_poly /
  eval_poly / init / a2nlsf). KAT-verified **bit-exact** against lsf_quant_io.json
  (TestA2NLSFMatchesC, worst abs err 0.0). smplLPCAnalyzeWithF2 (FFT-blocked) and
  the interpolation funcs remain scaffolded.
- scaffolded: constants + the five public envelope functions (smplWindowLPC20,
  smplLPCAnalyzeWithF2, smplLPCInterpol/Idx, smplA2NLSF16) with three-line stubs.
  Tests wired to lsf_quant_io.json (forward A→NLSF, bit-exact) and fe_dump.json
  (windowing exact + FFT-autocorr tolerance); both fail until implemented. The
  cross-module qlsf round-trip test is skipped pending #06/#10.
  Open: (a) smplLPCAnalyzeWithF2 needs a 512-pt real FFT (no module/datasheet yet);
  (b) the registry's lsf_vectors.json pins the LSF wire (#05/#06), not this
  front-end — lpc validates against lsf_quant_io.json + fe_dump.json.

### mlow/mem
- implemented: SmplMem accessors (LE U8/U16/U32, signed I16/I32, out-of-region
  zero fallback, CDFAt 2-byte stride). Heap ROM loaded via go:embed from
  mlow/smpl_cc_blob.json (moved out of testdata per review) behind a sync.Once
  singleton. Load/pointer + accessor-semantics + cosine-transcription tests pass;
  byte-exact CDF KAT skipped — mem has no direct vector in the reference, so
  smpl_tables.json is verified transitively by the decode modules.
- scaffolded: SmplMem type + accessor signatures; cosine table
  (silkLSFCosTabFIXQ12, 129 entries) transcribed verbatim.

### mlow/rangecoder
- KAT-verified: decoder replays the 2000-op and 1500-op CDF scripts to the listed
  values; encoder re-encodes both byte-identically to rc_vectors.json (4/4 tests).
- implemented: full RangeDecoder + RangeEncoder bodies (ec_dec/ec_enc) as a
  uint32-modular port; sticky Err/err fields, no error returns.
- scaffolded: RangeDecoder + RangeEncoder types and all method signatures; four
  KAT tests wired to testdata/rc_vectors.json (decode + re-encode).

### mlow/toc
- KAT-verified: ParseSmplTOC matches toc_vectors.json (256/256 byte values).
- implemented: ParseSmplTOC body + standardOpusFrameMs helper.
- scaffolded: SmplTOC type + ParseSmplTOC signature + exhaustive KAT test wired
  to testdata/toc_vectors.json (256 byte values).

### Planning
- Datasheets for all 28 modules under `datasheets/`: each carries the reference
  source verbatim, the Go envelope (signatures only), and implementation
  suggestions. Verbatim source verified complete (line-count match vs source);
  7 initially-truncated sheets re-pasted in full.
- Project framework: `PLAN.md` (engineering plan), `AGENTS.md` (human-audited
  module-by-module build protocol), `MODULES.md` (module registry + build order),
  per-module datasheets under `datasheets/`.

<!--
Entry template (newest first), grouped by module:

### mlow/toc
- KAT-verified: smpl TOC parser matches toc_vectors.json (256/256 byte values).
- implemented: ParseSmplTOC body.
- scaffolded: SmplTOC type + ParseSmplTOC signature + KAT test.
-->
