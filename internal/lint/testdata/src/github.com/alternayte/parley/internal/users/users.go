package users

type User struct {
	ID     string
	Name   string
	Image  string
	Email  string
	Custom map[string]any
}
