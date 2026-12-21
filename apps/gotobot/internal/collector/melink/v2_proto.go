package melink

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"
)

// Minimal, zero-dependency protobuf wire codec for the exact LINK 2.x messages
// extracted from talk-vault-v2's embedded FileDescriptorProto bundle.

type ClientType int32

const (
	ClientTypeUnspecified ClientType = 0
	ClientTypeFanApp      ClientType = 1
	ClientTypeWeb         ClientType = 2
	ClientTypeArtistApp   ClientType = 3
	ClientTypeCMS         ClientType = 4
)

type Platform int32

const (
	PlatformUnspecified Platform = 0
	PlatformIOS         Platform = 1
	PlatformAndroid     Platform = 2
	PlatformWeb         Platform = 3
)

type SessionKind int32

const (
	SessionKindUnspecified        SessionKind = 0
	SessionKindFull               SessionKind = 1
	SessionKindTenantSelection    SessionKind = 2
	SessionKindLinkIDRegistration SessionKind = 3
	SessionKindConsent            SessionKind = 4
)

type LaunchPhase int32

const (
	LaunchPhaseUnspecified     LaunchPhase = 0
	LaunchPhasePreparing       LaunchPhase = 1
	LaunchPhasePreRegistration LaunchPhase = 2
	LaunchPhaseWaiting         LaunchPhase = 3
	LaunchPhaseLive            LaunchPhase = 4
)

type MediaType int32

const (
	MediaTypeUnspecified MediaType = 0
	MediaTypeImage       MediaType = 1
	MediaTypeVideo       MediaType = 2
	MediaTypeAudio       MediaType = 3
	MediaTypeArchive     MediaType = 4
	MediaTypeLottie      MediaType = 5
)

type MediaVariant int32

const (
	VariantUnspecified MediaVariant = 0
	VariantOriginal    MediaVariant = 1
	VariantDisplay     MediaVariant = 2
	VariantHigh        MediaVariant = 3
	VariantThumbnail   MediaVariant = 4
	VariantStill       MediaVariant = 6
)

type OrderBy int32

const (
	OrderByUnspecified OrderBy = 0
	OrderByAtDesc      OrderBy = 1
	OrderByAtAsc       OrderBy = 2
)

type TimelineFilter int32

const (
	TimelineFilterUnspecified TimelineFilter = 0
	TimelineFilterMedia       TimelineFilter = 1
	TimelineFilterMyLetters   TimelineFilter = 2
)

type RevokeScope int32

const (
	RevokeScopeUnspecified RevokeScope = 0
	RevokeScopeThisDevice  RevokeScope = 1
	RevokeScopeAllDevices  RevokeScope = 2
)

type ClientInfo struct {
	ClientType ClientType
	DeviceID   string
	DeviceName string
	AppVersion string
	Platform   Platform
	OSVersion  string
}

type V2TokenPair struct {
	AccessToken           string
	AccessTokenExpiresAt  time.Time
	RefreshToken          string
	RefreshTokenExpiresAt time.Time
}

type FanSession struct {
	Tokens         V2TokenPair
	FanAccountUUID string
	TenantUUID     string
	SessionKind    SessionKind
}

type TenantInfo struct {
	TenantUUID  string
	Slug        string
	Name        string
	LaunchPhase LaunchPhase
	PublishedAt time.Time
	ReleasedAt  time.Time
}

type ArtistInfo struct {
	ArtistUUID string
	TenantUUID string
	Name       string
	RomajiName string
}

type TalkRoomInfo struct {
	TalkRoomUUID string
	Artist       ArtistInfo
	SortOrder    int32
}

type FanTalkRoom struct {
	Room             TalkRoomInfo
	Accessible       bool
	SubscriptionUUID string
	UnreadCount      int32
	LastSeenAt       time.Time
	LastMessageAt    time.Time
	ProfileMessage   string
	Access           int32
}

type ImageRef struct {
	URL          string
	URLExpiresAt time.Time
	WidthPX      int32
	HeightPX     int32
}

type VariantRef struct {
	Variant  MediaVariant
	Ref      ImageRef
	MimeType string
	ByteSize int64
}

type AssetRef struct {
	AssetUUID  string
	MediaType  MediaType
	Status     int32
	Variants   []VariantRef
	DurationMS int32
	WidthPX    int32
	HeightPX   int32
}

type V2Message struct {
	MessageUUID        string
	TalkRoomUUID       string
	Body               string
	Media              []AssetRef
	PublishedAt        time.Time
	Origin             int32
	Personal           bool
	Favorite           bool
	FavoriteAssetUUIDs []string
}

type V2SentLetter struct {
	LetterUUID        string
	TalkRoomUUID      string
	ArtistUUID        string
	SenderDisplayName string
	Body              string
	Status            int32
	CreatedAt         time.Time
	ConfirmedAt       time.Time
}

type TimelineEntry struct {
	Message  *V2Message
	MyLetter *V2SentLetter
	At       time.Time
}

type ListMessagesV2Request struct {
	TalkRoomUUID string
	Filter       TimelineFilter
	MediaType    MediaType
	OrderBy      OrderBy
	PageSize     int32
	Cursor       string
}

type ListMessagesV2Response struct {
	Entries    []TimelineEntry
	NextCursor string
}

type RefreshSessionV2Response struct {
	Tokens      V2TokenPair
	SessionKind SessionKind
	CMSRole     int32
}

// --- low-level wire encoder/decoder ---

type protoWriter struct{ buf []byte }

func (w *protoWriter) appendVarint(v uint64) {
	var tmp [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(tmp[:], v)
	w.buf = append(w.buf, tmp[:n]...)
}

func (w *protoWriter) tag(field int, wire int) {
	w.appendVarint(uint64(field)<<3 | uint64(wire))
}

func (w *protoWriter) writeString(field int, s string) {
	if s == "" {
		return
	}
	w.tag(field, 2)
	w.appendVarint(uint64(len(s)))
	w.buf = append(w.buf, s...)
}

func (w *protoWriter) writeBytes(field int, b []byte) {
	if len(b) == 0 {
		return
	}
	w.tag(field, 2)
	w.appendVarint(uint64(len(b)))
	w.buf = append(w.buf, b...)
}

func (w *protoWriter) writeMessage(field int, b []byte) {
	w.tag(field, 2)
	w.appendVarint(uint64(len(b)))
	w.buf = append(w.buf, b...)
}

func (w *protoWriter) writeVarint(field int, v int64) {
	if v == 0 {
		return
	}
	w.tag(field, 0)
	w.appendVarint(uint64(v))
}

func (w *protoWriter) writeBool(field int, v bool) {
	if !v {
		return
	}
	w.tag(field, 0)
	w.appendVarint(1)
}

func (w *protoWriter) writeTimestamp(field int, t time.Time) {
	if t.IsZero() {
		return
	}
	var sub protoWriter
	sub.writeVarint(1, t.UTC().Unix())
	sub.writeVarint(2, int64(t.UTC().Nanosecond()))
	w.writeMessage(field, sub.buf)
}

func iterateFields(data []byte, fn func(field int, wire int, val uint64, raw []byte) error) error {
	for len(data) > 0 {
		tag, n := binary.Uvarint(data)
		if n <= 0 {
			return errors.New("protobuf: invalid tag varint")
		}
		data = data[n:]
		field := int(tag >> 3)
		wire := int(tag & 7)
		if field == 0 {
			return errors.New("protobuf: field number 0")
		}
		switch wire {
		case 0: // varint
			v, m := binary.Uvarint(data)
			if m <= 0 {
				return errors.New("protobuf: invalid varint value")
			}
			data = data[m:]
			if err := fn(field, wire, v, nil); err != nil {
				return err
			}
		case 1: // 64-bit
			if len(data) < 8 {
				return errors.New("protobuf: truncated fixed64")
			}
			raw := data[:8]
			data = data[8:]
			if err := fn(field, wire, binary.LittleEndian.Uint64(raw), raw); err != nil {
				return err
			}
		case 2: // length-delimited
			l, m := binary.Uvarint(data)
			if m <= 0 || l > uint64(len(data)-m) || l > math.MaxInt32 {
				return errors.New("protobuf: invalid length-delimited field")
			}
			data = data[m:]
			raw := data[:l]
			data = data[l:]
			if err := fn(field, wire, 0, raw); err != nil {
				return err
			}
		case 5: // 32-bit
			if len(data) < 4 {
				return errors.New("protobuf: truncated fixed32")
			}
			raw := data[:4]
			data = data[4:]
			if err := fn(field, wire, uint64(binary.LittleEndian.Uint32(raw)), raw); err != nil {
				return err
			}
		default:
			return fmt.Errorf("protobuf: unsupported wire type %d", wire)
		}
	}
	return nil
}

func decodeTimestamp(data []byte) (time.Time, error) {
	var sec int64
	var nanos int32
	err := iterateFields(data, func(field, wire int, val uint64, _ []byte) error {
		if wire != 0 {
			return nil
		}
		switch field {
		case 1:
			sec = int64(val)
		case 2:
			nanos = int32(val)
		}
		return nil
	})
	if err != nil {
		return time.Time{}, err
	}
	if sec == 0 && nanos == 0 {
		return time.Time{}, nil
	}
	return time.Unix(sec, int64(nanos)).UTC(), nil
}

// --- request encoders ---

func encodeResolveTenantRequest(slug string) []byte {
	var w protoWriter
	w.writeString(1, slug)
	return w.buf
}

func encodeClientInfo(c ClientInfo) []byte {
	var w protoWriter
	w.writeVarint(1, int64(c.ClientType))
	w.writeString(2, c.DeviceID)
	w.writeString(3, c.DeviceName)
	w.writeString(4, c.AppVersion)
	w.writeVarint(5, int64(c.Platform))
	w.writeString(6, c.OSVersion)
	return w.buf
}

func encodeLoginWithPasswordRequest(email, password, tenantUUID string, client ClientInfo) []byte {
	var w protoWriter
	w.writeString(1, email)
	w.writeString(2, password)
	w.writeString(3, tenantUUID)
	w.writeMessage(4, encodeClientInfo(client))
	return w.buf
}

func encodeSelectTenantRequest(tenantUUID string) []byte {
	var w protoWriter
	w.writeString(1, tenantUUID)
	return w.buf
}

func encodeRefreshSessionRequest(refreshToken, appVersion string) []byte {
	var w protoWriter
	w.writeString(1, refreshToken)
	w.writeString(2, appVersion)
	return w.buf
}

func encodeRevokeSessionRequest(refreshToken string, scope RevokeScope) []byte {
	var w protoWriter
	w.writeString(1, refreshToken)
	w.writeVarint(2, int64(scope))
	return w.buf
}

func encodeGetTalkRoomRequest(roomUUID string) []byte {
	var w protoWriter
	w.writeString(1, roomUUID)
	return w.buf
}

func encodeListMessagesRequest(req ListMessagesV2Request) []byte {
	var w protoWriter
	w.writeString(1, req.TalkRoomUUID)
	w.writeVarint(2, int64(req.Filter))
	w.writeVarint(3, int64(req.MediaType))
	w.writeVarint(4, int64(req.OrderBy))
	if req.PageSize > 0 || req.Cursor != "" {
		var p protoWriter
		p.writeVarint(1, int64(req.PageSize))
		p.writeString(2, req.Cursor)
		w.writeMessage(5, p.buf)
	}
	return w.buf
}

// --- response decoders ---

func decodeTenantInfo(data []byte) (TenantInfo, error) {
	var out TenantInfo
	err := iterateFields(data, func(field, wire int, _ uint64, raw []byte) error {
		switch field {
		case 1:
			out.TenantUUID = string(raw)
		case 2:
			out.Slug = string(raw)
		case 3:
			out.Name = string(raw)
		case 6:
			if wire == 2 {
				return iterateFields(raw, func(lf, lw int, lv uint64, lr []byte) error {
					switch lf {
					case 1:
						out.LaunchPhase = LaunchPhase(lv)
					case 2:
						if t, e := decodeTimestamp(lr); e == nil {
							out.PublishedAt = t
						}
					case 3:
						if t, e := decodeTimestamp(lr); e == nil {
							out.ReleasedAt = t
						}
					}
					return nil
				})
			}
		}
		return nil
	})
	return out, err
}

func decodeResolveTenantResponse(data []byte) (TenantInfo, error) {
	var out TenantInfo
	err := iterateFields(data, func(field, wire int, _ uint64, raw []byte) error {
		if field == 1 && wire == 2 {
			t, e := decodeTenantInfo(raw)
			if e != nil {
				return e
			}
			out = t
		}
		return nil
	})
	return out, err
}

func decodeTokenPair(data []byte) (V2TokenPair, error) {
	var out V2TokenPair
	err := iterateFields(data, func(field, wire int, _ uint64, raw []byte) error {
		if wire != 2 {
			return nil
		}
		switch field {
		case 1:
			out.AccessToken = string(raw)
		case 2:
			t, e := decodeTimestamp(raw)
			if e != nil {
				return e
			}
			out.AccessTokenExpiresAt = t
		case 3:
			out.RefreshToken = string(raw)
		case 4:
			t, e := decodeTimestamp(raw)
			if e != nil {
				return e
			}
			out.RefreshTokenExpiresAt = t
		}
		return nil
	})
	return out, err
}

func decodeFanSession(data []byte) (FanSession, error) {
	var out FanSession
	err := iterateFields(data, func(field, wire int, val uint64, raw []byte) error {
		switch field {
		case 1:
			if wire == 2 {
				tp, e := decodeTokenPair(raw)
				if e != nil {
					return e
				}
				out.Tokens = tp
			}
		case 2:
			out.FanAccountUUID = string(raw)
		case 3:
			out.TenantUUID = string(raw)
		case 6:
			out.SessionKind = SessionKind(val)
		}
		return nil
	})
	return out, err
}

func decodeFanSessionEnvelope(data []byte) (FanSession, error) {
	var out FanSession
	err := iterateFields(data, func(field, wire int, _ uint64, raw []byte) error {
		if field == 1 && wire == 2 {
			s, e := decodeFanSession(raw)
			if e != nil {
				return e
			}
			out = s
		}
		return nil
	})
	return out, err
}

func decodeRefreshSessionResponse(data []byte) (RefreshSessionV2Response, error) {
	var out RefreshSessionV2Response
	err := iterateFields(data, func(field, wire int, val uint64, raw []byte) error {
		switch field {
		case 1:
			if wire == 2 {
				tp, e := decodeTokenPair(raw)
				if e != nil {
					return e
				}
				out.Tokens = tp
			}
		case 2:
			out.SessionKind = SessionKind(val)
		case 3:
			out.CMSRole = int32(val)
		}
		return nil
	})
	return out, err
}

func decodeArtistInfo(data []byte) (ArtistInfo, error) {
	var out ArtistInfo
	err := iterateFields(data, func(field, wire int, _ uint64, raw []byte) error {
		if wire != 2 {
			return nil
		}
		switch field {
		case 1:
			out.ArtistUUID = string(raw)
		case 2:
			out.TenantUUID = string(raw)
		case 3:
			out.Name = string(raw)
		case 4:
			out.RomajiName = string(raw)
		}
		return nil
	})
	return out, err
}

func decodeTalkRoomInfo(data []byte) (TalkRoomInfo, error) {
	var out TalkRoomInfo
	err := iterateFields(data, func(field, wire int, val uint64, raw []byte) error {
		switch field {
		case 1:
			out.TalkRoomUUID = string(raw)
		case 2:
			if wire == 2 {
				a, e := decodeArtistInfo(raw)
				if e != nil {
					return e
				}
				out.Artist = a
			}
		case 3:
			out.SortOrder = int32(val)
		}
		return nil
	})
	return out, err
}

func decodeFanTalkRoom(data []byte) (FanTalkRoom, error) {
	var out FanTalkRoom
	err := iterateFields(data, func(field, wire int, val uint64, raw []byte) error {
		switch field {
		case 1:
			if wire == 2 {
				r, e := decodeTalkRoomInfo(raw)
				if e != nil {
					return e
				}
				out.Room = r
			}
		case 2:
			out.Accessible = val != 0
		case 3:
			out.SubscriptionUUID = string(raw)
		case 4:
			out.UnreadCount = int32(val)
		case 5:
			if wire == 2 {
				t, e := decodeTimestamp(raw)
				if e != nil {
					return e
				}
				out.LastSeenAt = t
			}
		case 6:
			if wire == 2 {
				t, e := decodeTimestamp(raw)
				if e != nil {
					return e
				}
				out.LastMessageAt = t
			}
		case 8:
			out.ProfileMessage = string(raw)
		case 9:
			out.Access = int32(val)
		}
		return nil
	})
	return out, err
}

func decodeListTalkRoomsResponse(data []byte) ([]FanTalkRoom, error) {
	var rooms []FanTalkRoom
	err := iterateFields(data, func(field, wire int, _ uint64, raw []byte) error {
		if field == 1 && wire == 2 {
			r, e := decodeFanTalkRoom(raw)
			if e != nil {
				return e
			}
			rooms = append(rooms, r)
		}
		return nil
	})
	return rooms, err
}

func decodeGetTalkRoomResponse(data []byte) (FanTalkRoom, error) {
	var room FanTalkRoom
	err := iterateFields(data, func(field, wire int, _ uint64, raw []byte) error {
		if field == 1 && wire == 2 {
			r, e := decodeFanTalkRoom(raw)
			if e != nil {
				return e
			}
			room = r
		}
		return nil
	})
	return room, err
}

func decodeImageRef(data []byte) (ImageRef, error) {
	var out ImageRef
	err := iterateFields(data, func(field, wire int, val uint64, raw []byte) error {
		switch field {
		case 1:
			out.URL = string(raw)
		case 2:
			if wire == 2 {
				t, e := decodeTimestamp(raw)
				if e != nil {
					return e
				}
				out.URLExpiresAt = t
			}
		case 3:
			out.WidthPX = int32(val)
		case 4:
			out.HeightPX = int32(val)
		}
		return nil
	})
	return out, err
}

func decodeVariantRef(data []byte) (VariantRef, error) {
	var out VariantRef
	err := iterateFields(data, func(field, wire int, val uint64, raw []byte) error {
		switch field {
		case 1:
			out.Variant = MediaVariant(val)
		case 2:
			if wire == 2 {
				ref, e := decodeImageRef(raw)
				if e != nil {
					return e
				}
				out.Ref = ref
			}
		case 3:
			out.MimeType = string(raw)
		case 4:
			out.ByteSize = int64(val)
		}
		return nil
	})
	return out, err
}

func decodeAssetRef(data []byte) (AssetRef, error) {
	var out AssetRef
	err := iterateFields(data, func(field, wire int, val uint64, raw []byte) error {
		switch field {
		case 1:
			out.AssetUUID = string(raw)
		case 2:
			out.MediaType = MediaType(val)
		case 3:
			out.Status = int32(val)
		case 4:
			if wire == 2 {
				v, e := decodeVariantRef(raw)
				if e != nil {
					return e
				}
				out.Variants = append(out.Variants, v)
			}
		case 5:
			out.DurationMS = int32(val)
		case 6:
			out.WidthPX = int32(val)
		case 7:
			out.HeightPX = int32(val)
		}
		return nil
	})
	return out, err
}

func decodeV2Message(data []byte) (V2Message, error) {
	var out V2Message
	err := iterateFields(data, func(field, wire int, val uint64, raw []byte) error {
		switch field {
		case 1:
			out.MessageUUID = string(raw)
		case 2:
			out.TalkRoomUUID = string(raw)
		case 3:
			out.Body = string(raw)
		case 4:
			if wire == 2 {
				a, e := decodeAssetRef(raw)
				if e != nil {
					return e
				}
				out.Media = append(out.Media, a)
			}
		case 5:
			if wire == 2 {
				t, e := decodeTimestamp(raw)
				if e != nil {
					return e
				}
				out.PublishedAt = t
			}
		case 6:
			out.Origin = int32(val)
		case 7:
			out.Personal = val != 0
		case 8:
			out.Favorite = val != 0
		case 9:
			if wire == 2 {
				out.FavoriteAssetUUIDs = append(out.FavoriteAssetUUIDs, string(raw))
			}
		}
		return nil
	})
	return out, err
}

func decodeV2SentLetter(data []byte) (V2SentLetter, error) {
	var out V2SentLetter
	err := iterateFields(data, func(field, wire int, val uint64, raw []byte) error {
		switch field {
		case 1:
			out.LetterUUID = string(raw)
		case 2:
			out.TalkRoomUUID = string(raw)
		case 3:
			out.ArtistUUID = string(raw)
		case 4:
			out.SenderDisplayName = string(raw)
		case 5:
			out.Body = string(raw)
		case 6:
			out.Status = int32(val)
		case 11:
			if wire == 2 {
				t, e := decodeTimestamp(raw)
				if e != nil {
					return e
				}
				out.CreatedAt = t
			}
		case 12:
			if wire == 2 {
				t, e := decodeTimestamp(raw)
				if e != nil {
					return e
				}
				out.ConfirmedAt = t
			}
		}
		return nil
	})
	return out, err
}

func decodeTimelineEntry(data []byte) (TimelineEntry, error) {
	var out TimelineEntry
	err := iterateFields(data, func(field, wire int, _ uint64, raw []byte) error {
		if wire != 2 {
			return nil
		}
		switch field {
		case 1:
			m, e := decodeV2Message(raw)
			if e != nil {
				return e
			}
			out.Message = &m
		case 2:
			l, e := decodeV2SentLetter(raw)
			if e != nil {
				return e
			}
			out.MyLetter = &l
		case 3:
			t, e := decodeTimestamp(raw)
			if e != nil {
				return e
			}
			out.At = t
		}
		return nil
	})
	return out, err
}

func decodeListMessagesResponse(data []byte) (ListMessagesV2Response, error) {
	var out ListMessagesV2Response
	err := iterateFields(data, func(field, wire int, _ uint64, raw []byte) error {
		if wire != 2 {
			return nil
		}
		switch field {
		case 1:
			entry, e := decodeTimelineEntry(raw)
			if e != nil {
				return e
			}
			out.Entries = append(out.Entries, entry)
		case 2:
			return iterateFields(raw, func(pf, pw int, _ uint64, pr []byte) error {
				if pf == 1 && pw == 2 {
					out.NextCursor = string(pr)
				}
				return nil
			})
		}
		return nil
	})
	return out, err
}
