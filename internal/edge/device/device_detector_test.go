package device

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
	"go.uber.org/zap"

	"github.com/edgecomet/engine/internal/common/config"
	"github.com/edgecomet/engine/internal/edge/edgectx"
	"github.com/edgecomet/engine/pkg/pattern"
	"github.com/edgecomet/engine/pkg/types"
)

func TestDeviceDetector_DetectDimension(t *testing.T) {
	detector := NewDeviceDetector()
	logger := zap.NewNop()

	host := &types.Host{
		UnmatchedDimension: "desktop",
		Dimensions: map[string]types.Dimension{
			"mobile": {
				ID:      2,
				MatchUA: []string{"*Googlebot-Mobile*", "*iPhone*", "*Android*"},
			},
			"desktop": {
				ID:      1,
				MatchUA: []string{"*Googlebot*", "*bingbot*"},
			},
		},
	}

	// Compile patterns for all dimensions
	for name, dim := range host.Dimensions {
		err := dim.CompileMatchUAPatterns()
		if err != nil {
			t.Fatalf("Failed to compile patterns for dimension %s: %v", name, err)
		}
		host.Dimensions[name] = dim
	}

	tests := []struct {
		name              string
		userAgent         string
		expectedDimension string
		expectedMatched   bool
	}{
		{
			name:              "Googlebot desktop",
			userAgent:         "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
			expectedDimension: "desktop",
			expectedMatched:   true,
		},
		{
			name:              "Googlebot mobile",
			userAgent:         "Mozilla/5.0 (Linux; Android 6.0.1; Nexus 5X Build/MMB29P) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/W.X.Y.Z Mobile Safari/537.36 (compatible; Googlebot-Mobile)",
			expectedDimension: "mobile",
			expectedMatched:   true,
		},
		{
			name:              "iPhone user agent",
			userAgent:         "Mozilla/5.0 (iPhone; CPU iPhone OS 14_0 like Mac OS X) AppleWebKit/605.1.15",
			expectedDimension: "mobile",
			expectedMatched:   true,
		},
		{
			name:              "Unknown user agent - no match",
			userAgent:         "Unknown/1.0",
			expectedDimension: "",
			expectedMatched:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &fasthttp.RequestCtx{}
			ctx.Request.Header.SetUserAgent(tt.userAgent)

			renderCtx := edgectx.NewRenderContext("test-request", ctx, logger, 30*time.Second).WithHost(host)
			dimension, matched := detector.DetectDimension(renderCtx)
			assert.Equal(t, tt.expectedDimension, dimension)
			assert.Equal(t, tt.expectedMatched, matched)
		})
	}
}

func TestDeviceDetector_DetectDimensionNoMatch(t *testing.T) {
	detector := NewDeviceDetector()
	logger := zap.NewNop()

	host := &types.Host{
		UnmatchedDimension: "mobile",
		Dimensions: map[string]types.Dimension{
			"mobile": {
				ID:      1,
				MatchUA: []string{"*Googlebot-Mobile*"},
			},
		},
	}

	// Compile patterns for all dimensions
	for name, dim := range host.Dimensions {
		err := dim.CompileMatchUAPatterns()
		if err != nil {
			t.Fatalf("Failed to compile patterns for dimension %s: %v", name, err)
		}
		host.Dimensions[name] = dim
	}

	ctx := &fasthttp.RequestCtx{}
	ctx.Request.Header.SetUserAgent("Unknown/1.0")

	renderCtx := edgectx.NewRenderContext("test-request", ctx, logger, 30*time.Second).WithHost(host)
	dimension, matched := detector.DetectDimension(renderCtx)
	assert.Equal(t, "", dimension, "DeviceDetector should return empty string for unmatched User-Agent")
	assert.False(t, matched, "Unknown User-Agent should not match any pattern")
}

func TestDeviceDetector_DetectDimension_RegexpPatterns(t *testing.T) {
	detector := NewDeviceDetector()
	logger := zap.NewNop()

	// Create dimensions with regexp patterns
	mobileDim := types.Dimension{
		ID:      2,
		MatchUA: []string{"~Mobile.*Googlebot"},
	}
	desktopDim := types.Dimension{
		ID:      1,
		MatchUA: []string{"~*googlebot"},
	}

	// Compile patterns
	err := mobileDim.CompileMatchUAPatterns()
	assert.NoError(t, err)
	err = desktopDim.CompileMatchUAPatterns()
	assert.NoError(t, err)

	host := &types.Host{
		Dimensions: map[string]types.Dimension{
			"mobile":  mobileDim,
			"desktop": desktopDim,
		},
	}

	tests := []struct {
		name              string
		userAgent         string
		expectedDimension string
		expectedMatched   bool
	}{
		{
			name:              "Mobile Googlebot matches mobile regexp",
			userAgent:         "Mozilla/5.0 (Linux; Android 6.0.1) Mobile Safari/537.36 (compatible; Googlebot/2.1)",
			expectedDimension: "mobile",
			expectedMatched:   true,
		},
		{
			name:              "Desktop Googlebot matches case-insensitive regexp",
			userAgent:         "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
			expectedDimension: "desktop",
			expectedMatched:   true,
		},
		{
			name:              "Case variations match case-insensitive regexp",
			userAgent:         "Mozilla/5.0 (compatible; GOOGLEBOT/2.1)",
			expectedDimension: "desktop",
			expectedMatched:   true,
		},
		{
			name:              "Unknown user agent - no match",
			userAgent:         "Unknown/1.0",
			expectedDimension: "",
			expectedMatched:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &fasthttp.RequestCtx{}
			ctx.Request.Header.SetUserAgent(tt.userAgent)

			renderCtx := edgectx.NewRenderContext("test-request", ctx, logger, 30*time.Second).WithHost(host)
			dimension, matched := detector.DetectDimension(renderCtx)
			assert.Equal(t, tt.expectedDimension, dimension)
			assert.Equal(t, tt.expectedMatched, matched)
		})
	}
}

func TestDeviceDetector_DetectDimension_PatternPriority(t *testing.T) {
	detector := NewDeviceDetector()
	logger := zap.NewNop()

	// Create dimensions with different pattern types
	// mobile uses regexp
	mobileDim := types.Dimension{
		ID:      2,
		MatchUA: []string{"~Mobile.*Googlebot"},
	}
	// desktop uses wildcard (wildcard has higher priority than regexp)
	desktopDim := types.Dimension{
		ID:      1,
		MatchUA: []string{"*Googlebot*"},
	}

	// Compile patterns
	err := mobileDim.CompileMatchUAPatterns()
	assert.NoError(t, err)
	err = desktopDim.CompileMatchUAPatterns()
	assert.NoError(t, err)

	host := &types.Host{
		Dimensions: map[string]types.Dimension{
			"mobile":  mobileDim,
			"desktop": desktopDim,
		},
	}

	tests := []struct {
		name              string
		userAgent         string
		expectedDimension string
		reason            string
	}{
		{
			name:              "Mobile Googlebot matches desktop wildcard (priority)",
			userAgent:         "Mozilla/5.0 (Linux) Mobile Safari (compatible; Googlebot/2.1)",
			expectedDimension: "desktop",
			reason:            "Wildcard patterns have higher priority than regexp",
		},
		{
			name:              "Desktop Googlebot matches desktop wildcard",
			userAgent:         "Mozilla/5.0 (compatible; Googlebot/2.1)",
			expectedDimension: "desktop",
			reason:            "Only desktop pattern matches (no Mobile in UA)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &fasthttp.RequestCtx{}
			ctx.Request.Header.SetUserAgent(tt.userAgent)

			renderCtx := edgectx.NewRenderContext("test-request", ctx, logger, 30*time.Second).WithHost(host)
			dimension, matched := detector.DetectDimension(renderCtx)
			assert.Equal(t, tt.expectedDimension, dimension, tt.reason)
			assert.True(t, matched)
		})
	}
}

func TestDeviceDetector_DetectDimension_BlockDimension(t *testing.T) {
	detector := NewDeviceDetector()
	logger := zap.NewNop()

	scrapersDim := types.Dimension{
		ID:      3,
		Action:  types.ActionBlock,
		MatchUA: []string{"*SemrushBot*"},
	}
	desktopDim := types.Dimension{
		ID:      1,
		MatchUA: []string{"*Googlebot*"},
	}

	err := scrapersDim.CompileMatchUAPatterns()
	require.NoError(t, err)
	err = desktopDim.CompileMatchUAPatterns()
	require.NoError(t, err)

	host := &types.Host{
		Dimensions: map[string]types.Dimension{
			"scrapers": scrapersDim,
			"desktop":  desktopDim,
		},
	}

	ctx := &fasthttp.RequestCtx{}
	ctx.Request.Header.SetUserAgent("Mozilla/5.0 (compatible; SemrushBot/7~bl; +http://www.semrush.com/bot.html)")

	renderCtx := edgectx.NewRenderContext("test-request", ctx, logger, 30*time.Second).WithHost(host)
	dimension, matched := detector.DetectDimension(renderCtx)
	assert.Equal(t, "scrapers", dimension)
	assert.True(t, matched)
}

func TestDeviceDetector_DetectDimension_BypassDimensionWithPattern(t *testing.T) {
	detector := NewDeviceDetector()
	logger := zap.NewNop()

	bypassDim := types.Dimension{
		ID:      2,
		Action:  types.ActionBypass,
		MatchUA: []string{"*Chrome*"},
	}
	desktopDim := types.Dimension{
		ID:      1,
		MatchUA: []string{"*Googlebot*"},
	}

	err := bypassDim.CompileMatchUAPatterns()
	require.NoError(t, err)
	err = desktopDim.CompileMatchUAPatterns()
	require.NoError(t, err)

	host := &types.Host{
		Dimensions: map[string]types.Dimension{
			"bypass":  bypassDim,
			"desktop": desktopDim,
		},
	}

	ctx := &fasthttp.RequestCtx{}
	ctx.Request.Header.SetUserAgent("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/120.0.0.0 Safari/537.36")

	renderCtx := edgectx.NewRenderContext("test-request", ctx, logger, 30*time.Second).WithHost(host)
	dimension, matched := detector.DetectDimension(renderCtx)
	assert.Equal(t, "bypass", dimension)
	assert.True(t, matched)
}

func TestDeviceDetector_DetectDimension_BypassWithoutPatternNoMatch(t *testing.T) {
	detector := NewDeviceDetector()
	logger := zap.NewNop()

	bypassDim := types.Dimension{
		ID:     2,
		Action: types.ActionBypass,
	}
	desktopDim := types.Dimension{
		ID:      1,
		MatchUA: []string{"*Googlebot*"},
	}

	err := bypassDim.CompileMatchUAPatterns()
	require.NoError(t, err)
	err = desktopDim.CompileMatchUAPatterns()
	require.NoError(t, err)

	host := &types.Host{
		Dimensions: map[string]types.Dimension{
			"bypass":  bypassDim,
			"desktop": desktopDim,
		},
	}

	ctx := &fasthttp.RequestCtx{}
	ctx.Request.Header.SetUserAgent("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/120.0.0.0 Safari/537.36")

	renderCtx := edgectx.NewRenderContext("test-request", ctx, logger, 30*time.Second).WithHost(host)
	dimension, matched := detector.DetectDimension(renderCtx)
	assert.Equal(t, "", dimension)
	assert.False(t, matched)
}

func TestDeviceDetector_DetectDimension_TieBreakByDimensionID(t *testing.T) {
	detector := NewDeviceDetector()
	logger := zap.NewNop()

	// Both dimensions have wildcard patterns of the same length
	dimA := types.Dimension{
		ID:      5,
		MatchUA: []string{"*TestBot*"},
	}
	dimB := types.Dimension{
		ID:      2,
		MatchUA: []string{"*TestBot*"},
	}

	err := dimA.CompileMatchUAPatterns()
	require.NoError(t, err)
	err = dimB.CompileMatchUAPatterns()
	require.NoError(t, err)

	host := &types.Host{
		Dimensions: map[string]types.Dimension{
			"alpha": dimA,
			"beta":  dimB,
		},
	}

	ctx := &fasthttp.RequestCtx{}
	ctx.Request.Header.SetUserAgent("Mozilla/5.0 (compatible; TestBot/1.0)")

	renderCtx := edgectx.NewRenderContext("test-request", ctx, logger, 30*time.Second).WithHost(host)
	dimension, matched := detector.DetectDimension(renderCtx)
	assert.Equal(t, "beta", dimension, "Lower dimension ID should win in tie-breaking")
	assert.True(t, matched)
}

// Named for what it actually asserts: the block dimension wins because it is a block
// dimension, not because its pattern is a regexp. Regexp-vs-wildcard ordering is covered
// by TestDeviceDetector_DetectDimension_WildcardBeatsRegexpWhenBothMatch and the catch-all
// cases below.
func TestDeviceDetector_DetectDimension_BlockDimensionBeatsWildcardAcrossDimensions(t *testing.T) {
	detector := NewDeviceDetector()
	logger := zap.NewNop()

	// Block dimension uses regexp
	blockDim := types.Dimension{
		ID:      3,
		Action:  types.ActionBlock,
		MatchUA: []string{"~.*ScrapeBot.*"},
	}
	// Render dimension uses wildcard
	renderDim := types.Dimension{
		ID:      1,
		MatchUA: []string{"*ScrapeBot*"},
	}

	err := blockDim.CompileMatchUAPatterns()
	require.NoError(t, err)
	err = renderDim.CompileMatchUAPatterns()
	require.NoError(t, err)

	host := &types.Host{
		Dimensions: map[string]types.Dimension{
			"blocked": blockDim,
			"desktop": renderDim,
		},
	}

	ctx := &fasthttp.RequestCtx{}
	ctx.Request.Header.SetUserAgent("Mozilla/5.0 (compatible; ScrapeBot/2.0)")

	renderCtx := edgectx.NewRenderContext("test-request", ctx, logger, 30*time.Second).WithHost(host)
	dimension, matched := detector.DetectDimension(renderCtx)
	assert.Equal(t, "blocked", dimension, "Block dimension takes priority regardless of pattern type")
	assert.True(t, matched)
}

// A wildcard carrying literal characters is still more specific than a regexp.
func TestDeviceDetector_DetectDimension_WildcardBeatsRegexpWhenBothMatch(t *testing.T) {
	dims := map[string]types.Dimension{
		"desktop": {ID: 1, MatchUA: []string{"*ScrapeBot*"}},
		"mobile":  {ID: 2, MatchUA: []string{"~.*ScrapeBot.*"}},
	}

	dimension, matched := detectWithDimensions(t, dims, "Mozilla/5.0 (compatible; ScrapeBot/2.0)")
	assert.True(t, matched)
	assert.Equal(t, "desktop", dimension, "Wildcard with literals outranks regexp")
}

// A bare catch-all is the fallback and must never shadow a regexp that matches.
func TestDeviceDetector_DetectDimension_CatchAllNeverShadowsRegexp(t *testing.T) {
	dims := map[string]types.Dimension{
		"bypass":  {ID: 0, Action: types.ActionBypass, MatchUA: []string{"*"}},
		"desktop": {ID: 1, MatchUA: []string{"~.*ScrapeBot.*"}},
	}

	dimension, matched := detectWithDimensions(t, dims, "Mozilla/5.0 (compatible; ScrapeBot/2.0)")
	assert.True(t, matched)
	assert.Equal(t, "desktop", dimension, "Catch-all must sort after a matching regexp")
}

// A catch-all still catches user agents nothing else matches.
func TestDeviceDetector_DetectDimension_CatchAllMatchesUnknownUA(t *testing.T) {
	dims := map[string]types.Dimension{
		"bypass":  {ID: 0, Action: types.ActionBypass, MatchUA: []string{"*"}},
		"desktop": {ID: 1, MatchUA: []string{"~.*ScrapeBot.*"}},
	}

	dimension, matched := detectWithDimensions(t, dims, "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/120.0.0.0")
	assert.True(t, matched)
	assert.Equal(t, "bypass", dimension, "Catch-all remains the fallback")
}

// Production shape: a catch-all bypass dimension alongside alias-driven render dimensions.
// Bot aliases express every versioned user agent as a regexp, so a catch-all sorted above
// regexps would send all modern crawlers to bypass and never render them.
func TestDeviceDetector_DetectDimension_CatchAllWithAliasDrivenDimensions(t *testing.T) {
	dims := map[string]types.Dimension{
		"bypass": {ID: 0, Action: types.ActionBypass, MatchUA: []string{"*"}},
		"mobile": {ID: 1, MatchUA: []string{
			"$GooglebotSearchMobile", "$GoogleBotAdsMobileWeb", "$BingbotMobile", "$AIBots",
		}},
		"desktop": {ID: 2, MatchUA: []string{
			"$GooglebotSearchDesktop", "$GoogleBotAds", "$BingbotDesktop",
		}},
	}
	require.NoError(t, config.ExpandDimensionAliases(dims, "test", zap.NewNop()))

	tests := []struct {
		name      string
		userAgent string
		expected  string
	}{
		{
			name:      "Googlebot desktop matches an exact alias pattern",
			userAgent: "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
			expected:  "desktop",
		},
		{
			name:      "Googlebot mobile matches only a regexp alias pattern",
			userAgent: "Mozilla/5.0 (Linux; Android 6.0.1; Nexus 5X Build/MMB29P) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
			expected:  "mobile",
		},
		{
			name:      "ClaudeBot matches only a regexp alias pattern",
			userAgent: "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; ClaudeBot/1.0; +claudebot@anthropic.com)",
			expected:  "mobile",
		},
		{
			name:      "ChatGPT-User matches only a regexp alias pattern",
			userAgent: "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko); compatible; ChatGPT-User/1.0; +https://openai.com/bot",
			expected:  "mobile",
		},
		{
			name:      "Regular browser falls through to the catch-all",
			userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36",
			expected:  "bypass",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dimension, matched := detectWithDimensions(t, dims, tt.userAgent)
			assert.True(t, matched)
			assert.Equal(t, tt.expected, dimension)
		})
	}
}

// detectWithDimensions compiles the dimensions and resolves a user agent against them.
func detectWithDimensions(t *testing.T, dimensions map[string]types.Dimension, userAgent string) (string, bool) {
	t.Helper()

	for name, dimension := range dimensions {
		require.NoError(t, dimension.CompileMatchUAPatterns())
		dimensions[name] = dimension
	}

	ctx := &fasthttp.RequestCtx{}
	ctx.Request.Header.SetUserAgent(userAgent)
	renderCtx := edgectx.NewRenderContext("test-request", ctx, zap.NewNop(), 30*time.Second).
		WithHost(&types.Host{Dimensions: dimensions})

	return NewDeviceDetector().DetectDimension(renderCtx)
}

func TestDeviceDetector_DetectDimension_UnknownUANoPatterns(t *testing.T) {
	detector := NewDeviceDetector()
	logger := zap.NewNop()

	desktopDim := types.Dimension{
		ID:      1,
		MatchUA: []string{"*Googlebot*"},
	}
	bypassDim := types.Dimension{
		ID:     2,
		Action: types.ActionBypass,
	}
	blockDim := types.Dimension{
		ID:      3,
		Action:  types.ActionBlock,
		MatchUA: []string{"*SemrushBot*"},
	}

	err := desktopDim.CompileMatchUAPatterns()
	require.NoError(t, err)
	err = bypassDim.CompileMatchUAPatterns()
	require.NoError(t, err)
	err = blockDim.CompileMatchUAPatterns()
	require.NoError(t, err)

	host := &types.Host{
		Dimensions: map[string]types.Dimension{
			"desktop": desktopDim,
			"bypass":  bypassDim,
			"blocked": blockDim,
		},
	}

	ctx := &fasthttp.RequestCtx{}
	ctx.Request.Header.SetUserAgent("CompletelyUnknownAgent/1.0")

	renderCtx := edgectx.NewRenderContext("test-request", ctx, logger, 30*time.Second).WithHost(host)
	dimension, matched := detector.DetectDimension(renderCtx)
	assert.Equal(t, "", dimension)
	assert.False(t, matched)
}

// TestGoogleBotUserAgentMatching validates that bot alias patterns correctly match real Google bot user agents
// User agent strings are from Google's official documentation:
// https://developers.google.com/search/docs/crawling-indexing/overview-google-crawlers
func TestGoogleBotUserAgentMatching(t *testing.T) {
	tests := []struct {
		aliasName   string
		userAgent   string
		shouldMatch bool
		description string
	}{
		// GooglebotSearchDesktop - exact match patterns
		{
			aliasName:   "GooglebotSearchDesktop",
			userAgent:   "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
			shouldMatch: true,
			description: "Googlebot desktop - common format",
		},
		{
			aliasName:   "GooglebotSearchDesktop",
			userAgent:   "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; Googlebot/2.1; +http://www.google.com/bot.html) Safari/537.36",
			shouldMatch: true,
			description: "Googlebot desktop - WebKit format",
		},
		{
			aliasName:   "GooglebotSearchDesktop",
			userAgent:   "Googlebot/2.1 (+http://www.google.com/bot.html)",
			shouldMatch: true,
			description: "Googlebot desktop - minimal format",
		},
		{
			aliasName:   "GooglebotSearchDesktop",
			userAgent:   "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; Googlebot/2.1; +http://www.google.com/bot.html) Chrome/120.0.0.0 Safari/537.36",
			shouldMatch: true,
			description: "Googlebot desktop - Chrome version format (regexp pattern)",
		},
		{
			aliasName:   "GooglebotSearchDesktop",
			userAgent:   "Mozilla/5.0 AppleWebKit/537.36 (KHTML like Gecko; compatible; Googlebot/2.1; +http://www.google.com/bot.html) Chrome/115.0.5790.170 Safari/537.36",
			shouldMatch: true,
			description: "Googlebot desktop - Chrome without comma after KHTML (regexp pattern)",
		},
		{
			aliasName:   "GooglebotSearchDesktop",
			userAgent:   "Mozilla/5.0 (compatible; Google-InspectionTool/1.0)",
			shouldMatch: true,
			description: "Google-InspectionTool desktop (regexp pattern)",
		},
		{
			aliasName:   "GooglebotSearchDesktop",
			userAgent:   "Mozilla/5.0 (compatible; Google-InspectionTool/2.15)",
			shouldMatch: true,
			description: "Google-InspectionTool desktop - updated version (regexp pattern)",
		},
		{
			aliasName:   "GooglebotSearchDesktop",
			userAgent:   "Mozilla/5.0 (Linux; Android 6.0.1; Nexus 5X Build/MMB29P) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/153.0.8010.52 Mobile Safari/537.36 (compatible; Google-InspectionTool/1.0)",
			shouldMatch: false,
			description: "Google-InspectionTool mobile - should NOT match desktop patterns",
		},

		// GooglebotSearchMobile - mobile patterns
		{
			aliasName:   "GooglebotSearchMobile",
			userAgent:   "Mozilla/5.0 (Linux; Android 6.0.1; Nexus 5X Build/MMB29P) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
			shouldMatch: true,
			description: "Googlebot mobile - Nexus 5X with comma after KHTML (regexp pattern)",
		},
		{
			aliasName:   "GooglebotSearchMobile",
			userAgent:   "Mozilla/5.0 (Linux; Android 6.0.1; Nexus 5X Build/MMB29P) AppleWebKit/537.36 (KHTML like Gecko) Chrome/118.0.0.0 Mobile Safari/537.36 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
			shouldMatch: true,
			description: "Googlebot mobile - Nexus 5X without comma after KHTML (regexp pattern)",
		},
		{
			aliasName:   "GooglebotSearchMobile",
			userAgent:   "Mozilla/5.0 (Linux; Android 6.0.1; Nexus 5X Build/MMB29P) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/41.0.2272.96 Mobile Safari/537.36 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
			shouldMatch: true,
			description: "Googlebot mobile - exact match pattern",
		},
		{
			aliasName:   "GooglebotSearchMobile",
			userAgent:   "Mozilla/5.0 (Linux; Android 6.0.1; Nexus 5X Build/MMB29P) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/153.0.8010.52 Mobile Safari/537.36 (compatible; Google-InspectionTool/1.0)",
			shouldMatch: true,
			description: "Google-InspectionTool mobile (regexp pattern)",
		},
		{
			aliasName:   "GooglebotSearchMobile",
			userAgent:   "Mozilla/5.0 (Linux; Android 6.0.1; Nexus 5X Build/MMB29P) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/160.0.8500.0 Mobile Safari/537.36 (compatible; Google-InspectionTool/1.1)",
			shouldMatch: true,
			description: "Google-InspectionTool mobile - updated Chrome and tool versions (regexp pattern)",
		},

		// GoogleBotAds - desktop ads bot
		{
			aliasName:   "GoogleBotAds",
			userAgent:   "AdsBot-Google (+http://www.google.com/adsbot.html)",
			shouldMatch: true,
			description: "AdsBot-Google - desktop format",
		},

		// GoogleBotAdsMobileWeb - mobile ads bot
		{
			aliasName:   "GoogleBotAdsMobileWeb",
			userAgent:   "Mozilla/5.0 (iPhone; CPU iPhone OS 9_1 like Mac OS X) AppleWebKit/601.1.46 (KHTML, like Gecko) Version/9.0 Mobile/13B143 Safari/601.1 (compatible; AdsBot-Google-Mobile; +http://www.google.com/mobile/adsbot.html)",
			shouldMatch: true,
			description: "AdsBot-Google-Mobile - iPhone format (exact match)",
		},
		{
			aliasName:   "GoogleBotAdsMobileWeb",
			userAgent:   "Mozilla/5.0 (Linux; Android 6.0.1; Nexus 5X Build/MMB29P) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36 (compatible; AdsBot-Google-Mobile; +http://www.google.com/mobile/adsbot.html)",
			shouldMatch: true,
			description: "AdsBot-Google-Mobile - Android format (regexp pattern)",
		},

		// Negative tests - regular browsers should NOT match
		{
			aliasName:   "GooglebotSearchDesktop",
			userAgent:   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36",
			shouldMatch: false,
			description: "Regular Chrome browser - should NOT match Googlebot patterns",
		},
		{
			aliasName:   "GooglebotSearchDesktop",
			userAgent:   "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36",
			shouldMatch: false,
			description: "Chrome on macOS - should NOT match Googlebot patterns",
		},
		{
			aliasName:   "GooglebotSearchMobile",
			userAgent:   "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1",
			shouldMatch: false,
			description: "Safari on iPhone - should NOT match Googlebot patterns",
		},
		{
			aliasName:   "GooglebotSearchMobile",
			userAgent:   "Mozilla/5.0 (Linux; Android 13; Pixel 7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36",
			shouldMatch: false,
			description: "Chrome on Android - should NOT match Googlebot patterns",
		},
		{
			aliasName:   "GoogleBotAds",
			userAgent:   "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:120.0) Gecko/20100101 Firefox/120.0",
			shouldMatch: false,
			description: "Firefox - should NOT match AdsBot patterns",
		},
	}

	for _, tt := range tests {
		t.Run(tt.description, func(t *testing.T) {
			patterns, exists := config.GetBotAlias(tt.aliasName)
			require.True(t, exists, "Bot alias %s should exist", tt.aliasName)
			require.NotEmpty(t, patterns, "Bot alias %s should have patterns", tt.aliasName)

			// Compile all patterns for this alias
			var compiledPatterns []*pattern.Pattern
			for _, patternStr := range patterns {
				compiled, err := pattern.Compile(patternStr)
				require.NoError(t, err, "Pattern should compile: %s", patternStr)
				compiledPatterns = append(compiledPatterns, compiled)
			}

			// Check if user agent matches any pattern
			matched := false
			for _, compiledPattern := range compiledPatterns {
				if compiledPattern.Match(tt.userAgent) {
					matched = true
					break
				}
			}

			if tt.shouldMatch {
				assert.True(t, matched, "User agent should match at least one pattern in %s: %s", tt.aliasName, tt.userAgent)
			} else {
				assert.False(t, matched, "User agent should NOT match any pattern in %s: %s", tt.aliasName, tt.userAgent)
			}
		})
	}
}

// TestBingBotUserAgentMatching validates that Bing bot alias patterns correctly match real user agents
// User agent strings are from Microsoft's official documentation:
// https://www.bing.com/webmasters/help/which-crawlers-does-bing-use-8c184ec0
func TestBingBotUserAgentMatching(t *testing.T) {
	tests := []struct {
		aliasName   string
		userAgent   string
		shouldMatch bool
		description string
	}{
		// BingbotDesktop - desktop crawler patterns
		{
			aliasName:   "BingbotDesktop",
			userAgent:   "Mozilla/5.0 (compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm)",
			shouldMatch: true,
			description: "Bingbot desktop - common format",
		},
		{
			aliasName:   "BingbotDesktop",
			userAgent:   "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm) Chrome/120.0.0.0 Safari/537.36",
			shouldMatch: true,
			description: "Bingbot desktop - Chrome format (regexp pattern)",
		},
		{
			aliasName:   "BingbotDesktop",
			userAgent:   "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm) Chrome/115.0.5790.170 Safari/537.36 Edg/115.0.1901.203",
			shouldMatch: true,
			description: "Bingbot desktop - Chrome with Edge format (regexp pattern)",
		},

		// BingbotMobile - mobile crawler patterns
		{
			aliasName:   "BingbotMobile",
			userAgent:   "Mozilla/5.0 (iPhone; CPU iPhone OS 7_0 like Mac OS X) AppleWebKit/537.51.1 (KHTML, like Gecko) Version/7.0 Mobile/11A465 Safari/9537.53 (compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm)",
			shouldMatch: true,
			description: "Bingbot mobile - iPhone format (exact match)",
		},
		{
			aliasName:   "BingbotMobile",
			userAgent:   "Mozilla/5.0 (Windows Phone 8.1; ARM; Trident/7.0; Touch; rv:11.0; IEMobile/11.0; NOKIA; Lumia 530) like Gecko (compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm)",
			shouldMatch: true,
			description: "Bingbot mobile - Windows Phone format (exact match)",
		},
		{
			aliasName:   "BingbotMobile",
			userAgent:   "Mozilla/5.0 (Linux; Android 6.0.1; Nexus 5X Build/MMB29P) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36 (compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm)",
			shouldMatch: true,
			description: "Bingbot mobile - Android format (regexp pattern)",
		},
		{
			aliasName:   "BingbotMobile",
			userAgent:   "Mozilla/5.0 (Linux; Android 6.0.1; Nexus 5X Build/MMB29P) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/118.0.0.0 Mobile Safari/537.36 Edg/118.0.2088.46 (compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm)",
			shouldMatch: true,
			description: "Bingbot mobile - Android with Edge format (regexp pattern)",
		},

		// Negative tests - regular browsers should NOT match
		{
			aliasName:   "BingbotDesktop",
			userAgent:   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36",
			shouldMatch: false,
			description: "Regular Chrome browser - should NOT match Bingbot patterns",
		},
		{
			aliasName:   "BingbotDesktop",
			userAgent:   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36 Edg/120.0.0.0",
			shouldMatch: false,
			description: "Microsoft Edge browser - should NOT match Bingbot patterns",
		},
		{
			aliasName:   "BingbotMobile",
			userAgent:   "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1",
			shouldMatch: false,
			description: "Safari on iPhone - should NOT match Bingbot patterns",
		},
	}

	for _, tt := range tests {
		t.Run(tt.description, func(t *testing.T) {
			patterns, exists := config.GetBotAlias(tt.aliasName)
			require.True(t, exists, "Bot alias %s should exist", tt.aliasName)
			require.NotEmpty(t, patterns, "Bot alias %s should have patterns", tt.aliasName)

			// Compile all patterns for this alias
			var compiledPatterns []*pattern.Pattern
			for _, patternStr := range patterns {
				compiled, err := pattern.Compile(patternStr)
				require.NoError(t, err, "Pattern should compile: %s", patternStr)
				compiledPatterns = append(compiledPatterns, compiled)
			}

			// Check if user agent matches any pattern
			matched := false
			for _, compiledPattern := range compiledPatterns {
				if compiledPattern.Match(tt.userAgent) {
					matched = true
					break
				}
			}

			if tt.shouldMatch {
				assert.True(t, matched, "User agent should match at least one pattern in %s: %s", tt.aliasName, tt.userAgent)
			} else {
				assert.False(t, matched, "User agent should NOT match any pattern in %s: %s", tt.aliasName, tt.userAgent)
			}
		})
	}
}

// TestAIBotUserAgentMatching validates that AI bot alias patterns correctly match real user agents
// User agent strings are from respective companies' official documentation:
// - OpenAI: https://platform.openai.com/docs/bots
// - Perplexity: https://docs.perplexity.ai/docs/perplexitybot
// - Anthropic: https://docs.anthropic.com/en/api/bot
func TestAIBotUserAgentMatching(t *testing.T) {
	tests := []struct {
		aliasName   string
		userAgent   string
		shouldMatch bool
		description string
	}{
		// ChatGPTUserBot - OpenAI chat user bot
		{
			aliasName:   "ChatGPTUserBot",
			userAgent:   "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko); compatible; ChatGPT-User/1.0; +https://openai.com/bot",
			shouldMatch: true,
			description: "ChatGPT-User bot - exact match",
		},

		// OpenAISearchBot - OpenAI search bot
		{
			aliasName:   "OpenAISearchBot",
			userAgent:   "OAI-SearchBot/1.0; +https://openai.com/searchbot",
			shouldMatch: true,
			description: "OAI-SearchBot - wildcard match",
		},
		{
			aliasName:   "OpenAISearchBot",
			userAgent:   "Mozilla/5.0 (compatible; OAI-SearchBot/1.0; +https://openai.com/searchbot)",
			shouldMatch: true,
			description: "OAI-SearchBot - with prefix (wildcard match)",
		},

		// ChatGPTTrainingBot - OpenAI training bot
		{
			aliasName:   "ChatGPTTrainingBot",
			userAgent:   "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko); compatible; GPTBot/1.0; +https://openai.com/gptbot",
			shouldMatch: true,
			description: "GPTBot - version 1.0 (regexp pattern)",
		},
		{
			aliasName:   "ChatGPTTrainingBot",
			userAgent:   "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2; +https://openai.com/gptbot)",
			shouldMatch: true,
			description: "GPTBot - version 1.2 with parenthesis (regexp pattern)",
		},
		{
			aliasName:   "ChatGPTTrainingBot",
			userAgent:   "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko); compatible; GPTBot/2.5; +https://openai.com/gptbot",
			shouldMatch: true,
			description: "GPTBot - version 2.5 without closing paren (regexp pattern)",
		},

		// PerplexityBot - Perplexity search bot
		{
			aliasName:   "PerplexityBot",
			userAgent:   "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; PerplexityBot/1.0; +https://perplexity.ai/perplexitybot)",
			shouldMatch: true,
			description: "PerplexityBot - version 1.0 (regexp pattern)",
		},
		{
			aliasName:   "PerplexityBot",
			userAgent:   "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; PerplexityBot/2.3; +https://perplexity.ai/perplexitybot)",
			shouldMatch: true,
			description: "PerplexityBot - version 2.3 (regexp pattern)",
		},
		{
			aliasName:   "PerplexityBot",
			userAgent:   "Mozilla/5.0 (compatible; PerplexityBot/1.0; +https://perplexity.ai/perplexitybot)",
			shouldMatch: true,
			description: "PerplexityBot - short form used since 2026-10-29",
		},
		{
			aliasName:   "PerplexityBot",
			userAgent:   "Mozilla/5.0 (compatible; PerplexityBot/1.0; +https://perplexity.ai/bot)",
			shouldMatch: false,
			description: "PerplexityBot - foreign url is not matched",
		},

		// PerplexityUserBot - Perplexity user bot
		{
			aliasName:   "PerplexityUserBot",
			userAgent:   "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; Perplexity-User/1.0; +https://perplexity.ai/perplexity-user)",
			shouldMatch: true,
			description: "Perplexity-User bot - exact match",
		},
		{
			aliasName:   "PerplexityUserBot",
			userAgent:   "Mozilla/5.0 (compatible; Perplexity-User/1.0; +https://perplexity.ai/perplexity-user)",
			shouldMatch: true,
			description: "Perplexity-User bot - short form used since 2026-10-29",
		},

		// AnthropicBot - Anthropic Claude bot
		{
			aliasName:   "AnthropicBot",
			userAgent:   "ClaudeBot/1.0; +claudebot@anthropic.com",
			shouldMatch: true,
			description: "ClaudeBot - wildcard match",
		},
		{
			aliasName:   "AnthropicBot",
			userAgent:   "Mozilla/5.0 (compatible; ClaudeBot/1.0; +claudebot@anthropic.com)",
			shouldMatch: true,
			description: "ClaudeBot - with prefix (wildcard match)",
		},

		// AnthropicUserBot - Anthropic user bot
		{
			aliasName:   "AnthropicUserBot",
			userAgent:   "Claude-User",
			shouldMatch: true,
			description: "Claude-User bot - wildcard match",
		},
		{
			aliasName:   "AnthropicUserBot",
			userAgent:   "Mozilla/5.0 (compatible; Claude-User)",
			shouldMatch: true,
			description: "Claude-User bot - with prefix (wildcard match)",
		},

		// AnthropicSearchBot - Anthropic search bot
		{
			aliasName:   "AnthropicSearchBot",
			userAgent:   "Claude-SearchBot",
			shouldMatch: true,
			description: "Claude-SearchBot - wildcard match",
		},
		{
			aliasName:   "AnthropicSearchBot",
			userAgent:   "Mozilla/5.0 (compatible; Claude-SearchBot/1.0)",
			shouldMatch: true,
			description: "Claude-SearchBot - with prefix (wildcard match)",
		},

		// Negative tests - regular browsers should NOT match
		{
			aliasName:   "ChatGPTUserBot",
			userAgent:   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36",
			shouldMatch: false,
			description: "Regular Chrome browser - should NOT match ChatGPT patterns",
		},
		{
			aliasName:   "OpenAISearchBot",
			userAgent:   "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36",
			shouldMatch: false,
			description: "Chrome on macOS - should NOT match OpenAI patterns",
		},
		{
			aliasName:   "PerplexityBot",
			userAgent:   "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:120.0) Gecko/20100101 Firefox/120.0",
			shouldMatch: false,
			description: "Firefox - should NOT match Perplexity patterns",
		},
		{
			aliasName:   "AnthropicBot",
			userAgent:   "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1",
			shouldMatch: false,
			description: "Safari on iPhone - should NOT match Anthropic patterns",
		},
	}

	for _, tt := range tests {
		t.Run(tt.description, func(t *testing.T) {
			patterns, exists := config.GetBotAlias(tt.aliasName)
			require.True(t, exists, "Bot alias %s should exist", tt.aliasName)
			require.NotEmpty(t, patterns, "Bot alias %s should have patterns", tt.aliasName)

			// Compile all patterns for this alias
			var compiledPatterns []*pattern.Pattern
			for _, patternStr := range patterns {
				compiled, err := pattern.Compile(patternStr)
				require.NoError(t, err, "Pattern should compile: %s", patternStr)
				compiledPatterns = append(compiledPatterns, compiled)
			}

			// Check if user agent matches any pattern
			matched := false
			for _, compiledPattern := range compiledPatterns {
				if compiledPattern.Match(tt.userAgent) {
					matched = true
					break
				}
			}

			if tt.shouldMatch {
				assert.True(t, matched, "User agent should match at least one pattern in %s: %s", tt.aliasName, tt.userAgent)
			} else {
				assert.False(t, matched, "User agent should NOT match any pattern in %s: %s", tt.aliasName, tt.userAgent)
			}
		})
	}
}

// TestGoogleBotUserAgentMatchingComprehensive validates all bot aliases have valid patterns
func TestGoogleBotUserAgentMatchingComprehensive(t *testing.T) {
	// Ensure all bot aliases are accessible and have valid patterns
	aliases := config.GetAvailableAliases()
	require.NotEmpty(t, aliases, "Should have bot aliases defined")

	for _, aliasName := range aliases {
		t.Run(aliasName, func(t *testing.T) {
			patterns, exists := config.GetBotAlias(aliasName)
			require.True(t, exists, "Alias %s should exist", aliasName)
			require.NotEmpty(t, patterns, "Alias %s should have at least one pattern", aliasName)

			// All patterns should compile without errors
			for _, patternStr := range patterns {
				compiled, err := pattern.Compile(patternStr)
				require.NoError(t, err, "Pattern should compile for alias %s: %s", aliasName, patternStr)
				require.NotNil(t, compiled, "Compiled pattern should not be nil for %s", patternStr)
			}
		})
	}
}
