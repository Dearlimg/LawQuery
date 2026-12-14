package consultation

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
	return "这次未能核实" + label + "，建议向办理机构确认。"
}
