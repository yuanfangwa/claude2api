package service

import "strings"

// supportedRegionCodes 是 Anthropic 官方"支持访问的国家与地区"的 ISO 3166-1 alpha-2 码全集。
//
// 来源：https://platform.claude.com/docs/en/api/supported-regions
// 核对日期：2026-12-10，官方名单共 175 项；国家名经 iso-codes 标准数据映射为代码。
// 官方名单变更时需同步维护此表。
//
// 用途：出口的实测国家码不在此集合内即视为受限。采用"白名单"而非手写禁用名单，
// 是因为漏写支持地区只会多拦（可见、可纠正），而漏写禁用地区会让账号静默地从
// 不支持的地区访问上游。
//
// 注意：台湾（TW）在官方名单内；中国大陆、香港、澳门、俄罗斯等不在名单内。
// 乌克兰（UA）官方注明排除克里米亚、顿涅茨克、卢甘斯克三地，但 IP 定位无法稳定
// 区分到这一级，按支持处理。
const supportedRegionCodes = "AD AE AG AL AM AO AR AT AU AZ BA BB BD BE BF BG BH BI BJ BN BO BR BS BT BW BZ " +
	"CA CG CH CI CL CM CO CR CV CY CZ DE DJ DK DM DO DZ EC EE EG ES FI FJ FM FR GA GB GD GE GH GM GN GQ GR GT GW GY " +
	"HN HR HT HU ID IE IL IN IQ IS IT JM JO JP KE KG KH KI KM KN KR KW KZ LA LB LC LI LK LR LS LT LU LV MA MC MD ME " +
	"MG MH MK MN MR MT MU MV MW MX MY MZ NA NE NG NL NO NP NR NZ OM PA PE PG PH PK PL PS PT PW PY QA RO RS RW SA SB SC " +
	"SE SG SI SK SL SM SN SR ST SV SZ TD TG TH TJ TL TM TN TO TR TT TV TW TZ UA UG US UY UZ VA VC VN VU WS ZA ZM ZW"

// supportedRegions 是 supportedRegionCodes 解析后的集合。
var supportedRegions = newRegionCodeSet(supportedRegionCodes)

func newRegionCodeSet(codes string) map[string]bool {
	out := make(map[string]bool)
	for _, code := range strings.Fields(codes) {
		out[code] = true
	}
	return out
}

// RegionSupported 判断出口国家码是否在 Anthropic 官方支持名单内。
func RegionSupported(code string) bool {
	return supportedRegions[strings.ToUpper(strings.TrimSpace(code))]
}
