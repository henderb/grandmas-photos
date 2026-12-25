package main

import "testing"

func TestGivenName(t *testing.T) {
	for file, want := range map[string]string{
		"C:/Users/G/Desktop/Sparrow sings.jpg":     "Sparrow sings",
		"Christmas1998.jpg":                        "Christmas1998",
		"Dad fishing 1965 003.jpg":                 "Dad fishing 1965 003",
		"beach_house (2).JPG":                      "beach_house (2)",
		"Zoo.png":                                  "Zoo",
		"Mt. Hood, from the road.jpg":              "Mt. Hood, from the road",
		"IMG_2034.jpg":                             "",
		"DSC02009 (3).JPG":                         "",
		"P1010023.JPG":                             "",
		"100_1954.JPG":                             "",
		"IMG-20190704-WA0001.jpg":                  "",
		"PXL_20230102_030405678.MP.jpg":            "",
		"20180102_030405.jpg":                      "",
		"Scan 12 - Copy.jpg":                       "",
		"3f2504e0-4f89-11d3-9a0c-0305e82c3301.jpg": "",
		"AF1QipN3kd93jfkd93kfjd93kd.jpg":           "",
		"Screenshot_20210304-101112.png":           "",
	} {
		if got := givenName(file); got != want {
			t.Errorf("%s: %q, want %q", file, got, want)
		}
	}
	c, name := bestCopy([]Copy{{Path: "DCIM/IMG_1.jpg"}, {Path: "Birds/Sparrow.jpg"}})
	if c.Path != "Birds/Sparrow.jpg" || name != "Sparrow" {
		t.Error(c, name)
	}
}
