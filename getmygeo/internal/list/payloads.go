package list

type ListAllPayload struct {
    Filter string `json:"filter,omitempty" cli:"--filter" help:"enabled|disabled|active|inactive"`
    Name   string `json:"name,omitempty"   cli:"--name"   help:"Only this list"`
}

type ListGetPayload struct {
    Name string `json:"name" cli:"positional,required" help:"List name"`
}

type ListStatusPayload struct{}

type InspectPayload struct {
    Name string `json:"name" cli:"positional,required" help:"List name"`
}