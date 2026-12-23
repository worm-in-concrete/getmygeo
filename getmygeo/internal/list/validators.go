package list

type ListRegistry interface {
    HasList(name string) bool
}

func RequireName(_ context.Context, _ wireframe.Caller, p ListGetPayload) error {
    if p.Name == "" { return errors.New("name is required") }
    if !validListName(p.Name) { return errors.New("invalid list name") }
    return nil
}

func RequireExists(reg ListRegistry) wireframe.Validator[ListGetPayload] {
    return func(_ context.Context, _ wireframe.Caller, p ListGetPayload) error {
        if !reg.HasList(p.Name) {
            return fmt.Errorf("list %q not found", p.Name)
        }
        return nil
    }
}