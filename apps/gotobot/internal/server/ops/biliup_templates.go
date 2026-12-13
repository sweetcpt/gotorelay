package ops

import (
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"gotobot/internal/delivery"
	"gotobot/internal/scheduler/tasks"
)

type biliupOptionChoice struct {
	Value string `json:"value"`
	Label string `json:"label"`
	Group string `json:"group,omitempty"`
}

type biliupPartitionChoice struct {
	TID   int    `json:"tid"`
	Name  string `json:"name"`
	Group string `json:"group"`
}

type biliupDelayChoice struct {
	Seconds int    `json:"seconds"`
	Label   string `json:"label"`
}

type biliupOptionsResponse struct {
	Backend         string                  `json:"backend"`
	Partitions      []biliupPartitionChoice `json:"partitions"`
	Lines           []biliupOptionChoice    `json:"lines"`
	Submits         []biliupOptionChoice    `json:"submits"`
	LegacyLines     []biliupOptionChoice    `json:"legacy_lines"`
	LegacySubmits   []biliupOptionChoice    `json:"legacy_submits"`
	Copyrights      []biliupOptionChoice    `json:"copyrights"`
	DelayPresets    []biliupDelayChoice     `json:"delay_presets"`
	TitleLimit      int                     `json:"title_limit"`
	DescLimit       int                     `json:"desc_limit"`
	TagMaxCount     int                     `json:"tag_max_count"`
	TagMaxRunes     int                     `json:"tag_max_runes"`
	MinDelaySeconds int                     `json:"min_delay_seconds"`
}

type biliupFormatPreviewRequest struct {
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	SourceURL   string   `json:"source_url"`
	Partition   int      `json:"partition"`
	Copyright   int      `json:"copyright"`
	DTime       int      `json:"dtime"`
	Line        string   `json:"line"`
	Submit      string   `json:"submit"`
	Dynamic     string   `json:"dynamic"`
	NoReprint   bool     `json:"no_reprint"`
}

type biliupFormatPreviewResponse struct {
	Title            string   `json:"title"`
	TitleRunes       int      `json:"title_runes"`
	Description      string   `json:"description"`
	DescriptionRunes int      `json:"description_runes"`
	Tags             []string `json:"tags"`
	TagCount         int      `json:"tag_count"`
	Partition        int      `json:"partition"`
	Copyright        int      `json:"copyright"`
	Warnings         []string `json:"warnings"`
	CLIArgsPreview   []string `json:"cli_args_preview"`
}

func (d *Dashboard) biliupOptionsAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	backend, backendErr := d.deliveryConfig.BilibiliBackend()
	if backendErr != nil {
		backend = "unavailable"
	}
	lines := []biliupOptionChoice{
		{Value: "", Label: "自动选择线路"}, {Value: "tx", Label: "tx（腾讯云）"}, {Value: "bda2", Label: "bda2（百度云）"}, {Value: "bldsa", Label: "bldsa（B站自建）"}, {Value: "alia", Label: "alia（阿里云）"}, {Value: "txa", Label: "txa"}, {Value: "bda", Label: "bda"},
	}
	submits := []biliupOptionChoice{{Value: "", Label: "默认接口（biliup CLI）"}, {Value: "web", Label: "web（Web 投稿接口）"}, {Value: "app", Label: "app（客户端接口）"}, {Value: "b-cut-android", Label: "b-cut-android（必剪接口）"}}
	writeJSON(w, biliupOptionsResponse{
		Backend: backend,
		Partitions: []biliupPartitionChoice{
			{TID: 171, Name: "电子竞技", Group: "游戏"},
			{TID: 20, Name: "宅舞", Group: "舞蹈"},
			{TID: 17, Name: "单机游戏", Group: "游戏"},
			{TID: 21, Name: "日常", Group: "生活"},
			{TID: 138, Name: "搞笑", Group: "生活"},
			{TID: 24, Name: "MAD·AMV", Group: "动画"},
			{TID: 27, Name: "综合", Group: "动画"},
			{TID: 130, Name: "音乐综合", Group: "音乐"},
			{TID: 137, Name: "明星综合", Group: "娱乐"},
		},
		Lines:         lines,
		Submits:       submits,
		LegacyLines:   legacyBilibiliLineOptions(),
		LegacySubmits: legacyBilibiliSubmitOptions(),
		Copyrights: []biliupOptionChoice{
			{Value: "0", Label: "自动（有转载来源时选转载）"},
			{Value: "1", Label: "1 · 自制"},
			{Value: "2", Label: "2 · 转载"},
		},
		DelayPresets: []biliupDelayChoice{
			{Seconds: 0, Label: "立即投稿（不定时）"},
			{Seconds: 4 * 3600, Label: "4 小时后"},
			{Seconds: 8 * 3600, Label: "8 小时后"},
			{Seconds: 12 * 3600, Label: "12 小时后"},
			{Seconds: 24 * 3600, Label: "24 小时后"},
		},
		TitleLimit:      delivery.BilibiliTitleLimit,
		DescLimit:       delivery.BilibiliDescLimit,
		TagMaxCount:     delivery.BilibiliTagMaxCount,
		TagMaxRunes:     delivery.BilibiliTagMaxRunes,
		MinDelaySeconds: delivery.BilibiliMinDelaySeconds,
	}, http.StatusOK)
}

func (d *Dashboard) deliveryFormatPreviewAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !d.requireAdminWrite(w, r) {
		return
	}
	var req biliupFormatPreviewRequest
	if err := decodeJSON(w, r, &req); err != nil {
		http.Error(w, "Invalid format preview request", http.StatusBadRequest)
		return
	}
	formattedTitle := delivery.FormatBilibiliTitle(req.Title)
	formattedDesc := delivery.FormatBilibiliDescription(req.Description, req.SourceURL)
	formattedTags := delivery.FormatBilibiliTags(req.Tags)

	warnings := make([]string, 0, 4)
	if strings.TrimSpace(req.Title) != "" && utf8.RuneCountInString(strings.TrimSpace(req.Title)) > delivery.BilibiliTitleLimit {
		warnings = append(warnings, "标题超过 80 字，提交时将自动截断")
	}
	if utf8.RuneCountInString(strings.TrimSpace(req.Description)) > delivery.BilibiliDescLimit {
		warnings = append(warnings, "简介超过 2000 字，提交时将自动截断")
	}
	if len(req.Tags) > delivery.BilibiliTagMaxCount {
		warnings = append(warnings, "标签超过 12 个，将保留前 12 个有效标签")
	}
	for _, rawTag := range req.Tags {
		if utf8.RuneCountInString(strings.TrimSpace(rawTag)) > delivery.BilibiliTagMaxRunes {
			warnings = append(warnings, "存在超过 20 字的标签，提交时将按 20 字截断")
			break
		}
	}
	if req.Copyright == 2 && strings.TrimSpace(req.SourceURL) == "" {
		warnings = append(warnings, "稿件类型为转载时，建议确保来源链接非空")
	}

	previewReq := delivery.Request{
		Platform:       tasks.PlatformBilibili,
		Title:          req.Title,
		Description:    req.Description,
		Tags:           req.Tags,
		SourceURL:      req.SourceURL,
		Partition:      req.Partition,
		Copyright:      req.Copyright,
		DelaySeconds:   req.DTime,
		BilibiliLine:   req.Line,
		BilibiliSubmit: req.Submit,
		Dynamic:        req.Dynamic,
		NoReprint:      req.NoReprint,
	}
	args, _, err := delivery.BuildBiliupUploadArgs("<user-cookie>", 171, previewReq, []string{"<media-file>"}, time.Now().UTC())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	partition := req.Partition
	if partition <= 0 {
		partition = 171
	}
	effectiveCopyright := req.Copyright
	if effectiveCopyright == 0 {
		if strings.TrimSpace(req.SourceURL) != "" {
			effectiveCopyright = 2
		} else {
			effectiveCopyright = 1
		}
	}
	writeJSON(w, biliupFormatPreviewResponse{
		Title:            formattedTitle,
		TitleRunes:       utf8.RuneCountInString(formattedTitle),
		Description:      formattedDesc,
		DescriptionRunes: utf8.RuneCountInString(formattedDesc),
		Tags:             formattedTags,
		TagCount:         len(formattedTags),
		Partition:        partition,
		Copyright:        effectiveCopyright,
		Warnings:         warnings,
		CLIArgsPreview:   args,
	}, http.StatusOK)
}
