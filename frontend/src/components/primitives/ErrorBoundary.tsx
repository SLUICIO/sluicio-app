// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// ErrorBoundary keeps a failure inside one part of a page from blanking
// the whole app. Without one, an error while rendering (a code chunk that
// cannot be fetched after a deploy or a dropped connection, for example)
// unmounts everything above it and leaves a white page. The fallback gets
// a retry that renders the children again.

import { Component, type ReactNode } from "react";

interface Props {
  fallback: (retry: () => void, error: Error) => ReactNode;
  children: ReactNode;
}

interface State {
  error: Error | null;
}

export default class ErrorBoundary extends Component<Props, State> {
  state: State = { error: null };

  static getDerivedStateFromError(error: Error): State {
    return { error };
  }

  retry = () => this.setState({ error: null });

  render() {
    if (this.state.error) return this.props.fallback(this.retry, this.state.error);
    return this.props.children;
  }
}
