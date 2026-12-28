package uztracker

// Category ids are taken from Jackett's uztracker.yml (TorrentPier II).
// Only video categories are mapped; audio/book/software rows are skipped.
func typesForCategory(cat string) []string {
	switch cat {
	case "3", "5", "6", "7", "8", "10", "11", "12", "13", "14", "16", "24", "25", "30", "32", "33",
		"189", "190", "215", "223", "242", "344", "349", "430", "463", "512", "513", "514", "515", "516", "517":
		return []string{"movie"}
	case "36", "37", "39", "41", "45", "46", "48", "49", "51", "54", "56", "58", "59", "60", "61",
		"187", "188", "361", "362", "364", "365", "366", "403":
		return []string{"multfilm"}
	case "98", "345", "346", "347", "348", "460", "461", "462":
		return []string{"multserial"}
	case "97", "99", "100", "313", "333", "398", "410", "411", "412", "418", "419", "420", "421",
		"422", "423", "427", "428", "429", "499", "500", "501", "502", "503", "504", "505":
		return []string{"serial"}
	case "467", "468", "469", "470", "471", "472", "473", "474", "475", "476", "477", "478", "479", "480", "518":
		return []string{"docuserial", "documovie"}
	case "481", "482", "483", "484", "485", "486", "487", "488", "489", "490", "491", "492", "493", "510":
		return []string{"sport"}
	default:
		return nil
	}
}
