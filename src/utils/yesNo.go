package utils

import "strings"

func YesNoFromBool(b bool) string {
	if b {
		return "Yes"
	}
	return "No"
}

func BoolFromYesNo(str string) (answer, valid bool) {
	valid = false
	answer = false

	if strings.Contains(str, "Yes") {
		valid = true
		answer = true
	} else if strings.Contains(str, "No") {
		valid = true
		answer = false
	}
	return
}

func SimpleBoolFromYesNo(str string) (answer bool) {
	answer, _ = BoolFromYesNo(str)
	return
}
