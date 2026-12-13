package consultation

import (
	"regexp"
)

var (
	feeIntent   = regexp.MustCompile("出钱|费用|交费|花钱|要钱|收费|免费|多少钱|律师费|缴费")
	timeIntent  = regexp.MustCompile("打官司多久|多长时间|多久|审限|几个月|多少天|起诉期限|多长时[间日]")
	placeIntent = regexp.MustCompile("找谁|找哪|哪个部门|哪个机构|去哪|去哪里|联系哪|管辖|电话|具体地址|怎么办理")
)

func isFollowup(q string) bool {
	if materialFollowup.MatchString(q) {
		return true
	}
	if len([]rune(q)) > 32 {
		return false
	}
	return feeIntent.MatchString(q) || timeIntent.MatchString(q) || placeIntent.MatchString(q)
}

var gapLabels = map[string]string{
	"other_costs":    "复印、邮寄等支出的承担方式",
	"inspection_fee": "劳动监察投诉是否收费", "court_fee": "法院收费标准", "legal_aid": "律师费用或法律援助条件",
	"materials": "申请材料及证件要求", "trial_time": "法院审理期限", "duration": "实际结案或到账时间",
	"location": "当地受理机构、地址或电话", "procedure": "程序适用条件", "law": "本争点适用的具体规定",
}

func (s *runState) missing(key string) string {
	label := gapLabels[key]
	if label == "" || key == "law" {
		return mixedNotice
	}
	return "关于" + label + "，建议结合具体情况向办理机构核实。"
}
